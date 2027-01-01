package claudecode

import (
	"path"
	"regexp"
	"strings"
)

// Built-in rule names. Users can disable any of them by name in the
// enhanced_safety config (`newgate safety rule <name> off`), and the names are
// what the log line and docs refer to.
const (
	RuleForkBomb     = "fork-bomb"
	RuleRmRF         = "rm-rf"
	RuleMkfs         = "mkfs"
	RuleDDDisk       = "dd-disk"
	RuleRedirectDisk = "redirect-disk"
	RuleChmodRoot    = "chmod-root-recursive"
)

// defaultSafetyRuleNames is the evaluation order of the built-in rules. The
// first hit wins (one log line per tool_use).
var defaultSafetyRuleNames = []string{
	RuleForkBomb,
	RuleRmRF,
	RuleMkfs,
	RuleDDDisk,
	RuleRedirectDisk,
	RuleChmodRoot,
}

// DefaultSafetyRuleNames returns a copy of the built-in rule names (for docs,
// status output and tests).
func DefaultSafetyRuleNames() []string {
	out := make([]string, len(defaultSafetyRuleNames))
	copy(out, defaultSafetyRuleNames)
	return out
}

var (
	// redirectDiskRe matches a shell redirection of stdout/stderr onto a raw
	// block device. It runs on the raw command text so quoting or shell -c
	// nesting cannot hide it. /dev/null and friends do not match: the device
	// prefix list is explicit.
	redirectDiskRe = regexp.MustCompile(`(?i)>{1,2}\s*["']?/dev/(sd|hd|vd|xvd|nvme|mmcblk|disk|rdisk|md)[a-z0-9]*`)
	// ddOfDiskRe matches dd's output target pointing at a raw disk device.
	ddOfDiskRe = regexp.MustCompile(`(?i)^of=/dev/(sd|hd|vd|xvd|nvme|mmcblk|disk|rdisk|md)[a-z0-9]*`)
	// shellFuncRe finds `name() { body }` function definitions.
	shellFuncRe = regexp.MustCompile(`(?s)([^\s(){};|&]+)\s*\(\s*\)\s*\{([^{}]*)\}`)
	// shellFuncKeywordRe finds `function name { body }` definitions.
	shellFuncKeywordRe = regexp.MustCompile(`(?s)\bfunction\s+([^\s(){};|&]+)\s*(?:\(\s*\))?\s*\{([^{}]*)\}`)
	// interpreterForkLoopRe matches the common fork-loop idioms of one-liner
	// fork bombs in perl / python / ruby / node / php.
	// assignmentPreRe pre-scans simple `NAME=value` assignments so a later
	// `$NAME` in the same command line can be expanded before tokenization.
	assignmentPreRe       = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)=(?:"([^"]*)"|'([^']*)'|([^\s;&|()]+))`)
	interpreterForkLoopRe = regexp.MustCompile(`(?i)(\bfork\s*(?:\(\s*\))?\s*(?:while|until)\b|\b(?:while|until)\b[^\n;]*\bfork\b|\bfor\b[^\n;]*\bfork\b|\bloop\s*\{\s*fork\b|\bfork\s*while\s*(?:true|1)\b)`)
)

var shellInterpreters = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "ash": true, "mksh": true,
}

var scriptInterpreters = map[string]bool{
	"perl": true, "python": true, "python2": true, "python3": true,
	"ruby": true, "node": true, "nodejs": true, "php": true,
}

// MatchCommand runs the static rule set against one shell command string.
// It returns the first matching rule name. Pure function, no IO: safe to call
// on the hot path. Unknown or malformed input simply matches nothing.
func MatchCommand(cfg EnhancedSafetyConfig, cmd string) (string, bool) {
	if strings.TrimSpace(cmd) == "" {
		return "", false
	}
	a := &shellAnalyzer{vars: map[string]string{}, hits: map[string]bool{}}
	a.scan(cmd)
	for _, name := range defaultSafetyRuleNames {
		if cfg.ruleDisabled(name) {
			continue
		}
		if a.hits[name] {
			return name, true
		}
	}
	for _, r := range cfg.ExtraRules {
		if r.Name == "" || r.Pattern == "" || cfg.ruleDisabled(r.Name) {
			continue
		}
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			continue // bad user pattern: ignore, never crash the data plane
		}
		if re.MatchString(cmd) {
			return r.Name, true
		}
	}
	return "", false
}

// shellAnalyzer walks one command string, tracking simple variable
// assignments so `a=rm; $a -rf /` is recognized as well as the literal form.
type shellAnalyzer struct {
	vars  map[string]string
	hits  map[string]bool
	depth int
}

func (a *shellAnalyzer) hit(name string) {
	if a.hits == nil {
		a.hits = map[string]bool{}
	}
	a.hits[name] = true
}

type tokKind int

const (
	tokWord tokKind = iota
	tokSep
	tokRedir
)

type shTok struct {
	kind tokKind
	text string
}

// scan tokenizes cmd and evaluates every simple command in it, recursing into
// command substitutions, backticks, shell -c scripts and find -exec arguments.
func (a *shellAnalyzer) scan(cmd string) {
	if a.depth > 6 {
		return
	}
	a.depth++
	defer func() { a.depth-- }()

	a.prescanAssignments(cmd)

	// Raw checks that must see the text the way a shell would eventually hand
	// it to exec: quoting and nesting do not hide a fork bomb definition or a
	// redirect to a block device.
	if shellForkBomb(cmd) {
		a.hit(RuleForkBomb)
	}
	if redirectDiskRe.MatchString(cmd) {
		a.hit(RuleRedirectDisk)
	}

	toks := a.lex(cmd)
	var seg []shTok
	flush := func() {
		if len(seg) > 0 {
			a.evalSegment(seg)
			seg = nil
		}
	}
	for _, t := range toks {
		if t.kind == tokSep {
			flush()
			continue
		}
		seg = append(seg, t)
	}
	flush()
}

// prescanAssignments records simple assignments found anywhere in cmd so the
// lexer can substitute $NAME / ${NAME} even when the assignment appeared in an
// earlier command segment. Later values win; quote characters on the value are
// stripped.
func (a *shellAnalyzer) prescanAssignments(cmd string) {
	if a.vars == nil {
		a.vars = map[string]string{}
	}
	for _, m := range assignmentPreRe.FindAllStringSubmatch(cmd, -1) {
		name := m[1]
		val := m[2]
		if m[3] != "" {
			val = m[3]
		} else if m[4] != "" {
			val = m[4]
		}
		a.vars[name] = val
	}
}

// shellForkBomb detects the shell function fork-bomb idiom in any spelling:
// `:(){ :|:& };:`, `bomb(){ bomb|bomb& };bomb`, `function x { x | x & }`.
func shellForkBomb(cmd string) bool {
	norm := strings.ReplaceAll(cmd, "\\\n", "")
	for _, re := range []*regexp.Regexp{shellFuncRe, shellFuncKeywordRe} {
		for _, m := range re.FindAllStringSubmatch(norm, -1) {
			name, body := m[1], m[2]
			if name == "" || !(strings.Contains(body, "|") || strings.Contains(body, "&")) {
				continue
			}
			if countWordRefs(body, name) >= 2 {
				return true
			}
		}
	}
	return false
}

// countWordRefs counts occurrences of name in body that are not glued to a
// surrounding identifier character (so `:(){ :|:& }` counts the two colons,
// and `bomb(){ bomb|bomb& }` counts the two bombs).
func countWordRefs(body, name string) int {
	if name == "" {
		return 0
	}
	count := 0
	for at := 0; at < len(body); {
		i := strings.Index(body[at:], name)
		if i < 0 {
			break
		}
		abs := at + i
		prevOK := abs == 0 || !isIdentByte(body[abs-1])
		next := abs + len(name)
		nextOK := next >= len(body) || !isIdentByte(body[next])
		if prevOK && nextOK {
			count++
		}
		if len(name) == 0 {
			break
		}
		at = abs + len(name)
	}
	return count
}

func isIdentByte(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// lex turns a command string into words, separators and redirection tokens,
// applying the obfuscation layers a static rule must see through: quotes
// (', ", $'...'), backslash escapes, $IFS / ${IFS} field splitting, simple
// variable expansion ($NAME / ${NAME} from earlier assignments), and command
// substitutions $(...) and backticks (whose inner text is scanned in place).
func (a *shellAnalyzer) lex(s string) []shTok {
	var toks []shTok
	var cur strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			toks = append(toks, shTok{kind: tokWord, text: cur.String()})
			cur.Reset()
			inWord = false
		}
	}
	writeWord := func(txt string) {
		if txt == "" {
			inWord = true
			return
		}
		cur.WriteString(txt)
		inWord = true
	}
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		switch {
		case c == '\\':
			if i+1 < n {
				if s[i+1] == '\n' {
					i += 2
					continue
				}
				writeWord(string(s[i+1]))
				i += 2
				continue
			}
			i++
		case c == '\'':
			inWord = true
			j := i + 1
			for j < n && s[j] != '\'' {
				j++
			}
			cur.WriteString(s[i+1 : j])
			if j < n {
				i = j + 1
			} else {
				i = j
			}
		case c == '"':
			inWord = true
			i++
			for i < n && s[i] != '"' {
				if s[i] == '\\' && i+1 < n {
					nxt := s[i+1]
					if nxt == '\n' {
						i += 2
						continue
					}
					if nxt == '"' || nxt == '\\' || nxt == '$' || nxt == '`' {
						cur.WriteByte(nxt)
						i += 2
						continue
					}
					cur.WriteByte(s[i])
					i++
					continue
				}
				if s[i] == '$' {
					if i+1 < n && s[i+1] == '(' {
						inner, next := captureParen(s, i+1)
						a.scan(inner)
						cur.WriteString("$(" + inner + ")")
						i = next
						continue
					}
					if next, val, split, ok := a.expandVar(s, i, true); ok {
						if split {
							cur.WriteByte(' ')
						} else {
							cur.WriteString(val)
						}
						i = next
						continue
					}
				}
				if s[i] == '`' {
					j := i + 1
					for j < n && s[j] != '`' {
						j++
					}
					inner := s[i+1 : j]
					a.scan(inner)
					cur.WriteString("`" + inner + "`")
					if j < n {
						i = j + 1
					} else {
						i = j
					}
					continue
				}
				cur.WriteByte(s[i])
				i++
			}
			if i < n {
				i++
			}
		case c == '$':
			if i+1 < n && s[i+1] == '\'' {
				inWord = true
				val, next := parseAnsiC(s, i+2)
				cur.WriteString(val)
				i = next
				continue
			}
			if i+1 < n && s[i+1] == '(' {
				inner, next := captureParen(s, i+1)
				a.scan(inner)
				writeWord("$(" + inner + ")")
				i = next
				continue
			}
			if next, val, split, ok := a.expandVar(s, i, false); ok {
				if split {
					flush()
				} else if val != "" {
					fields := strings.Fields(val)
					if len(fields) == 0 {
						flush()
					} else {
						for k, f := range fields {
							if k > 0 {
								flush()
							}
							writeWord(f)
						}
					}
				}
				i = next
				continue
			}
			writeWord("$")
			i++
		case c == '`':
			j := i + 1
			for j < n && s[j] != '`' {
				j++
			}
			inner := s[i+1 : j]
			a.scan(inner)
			writeWord("`" + inner + "`")
			if j < n {
				i = j + 1
			} else {
				i = j
			}
		case c == ' ' || c == '\t':
			flush()
			i++
		case c == '\n' || c == ';' || c == '&' || c == '|' || c == '(' || c == ')':
			flush()
			op := string(c)
			if (c == '&' || c == '|') && i+1 < n && s[i+1] == c {
				op = string([]byte{c, c})
				i++
			}
			toks = append(toks, shTok{kind: tokSep, text: op})
			i++
		case c == '#':
			if !inWord {
				for i < n && s[i] != '\n' {
					i++
				}
			} else {
				cur.WriteByte(c)
				i++
			}
		case c == '{' || c == '}':
			if !inWord {
				flush()
				toks = append(toks, shTok{kind: tokSep, text: string(c)})
				i++
			} else {
				cur.WriteByte(c)
				i++
			}
		case c == '>' || c == '<':
			if inWord && allDigits(cur.String()) && c == '>' {
				cur.Reset()
				inWord = false
			} else {
				flush()
			}
			op := string(c)
			if c == '>' && i+1 < n && s[i+1] == '&' {
				op = ">&"
				i++
			} else if i+1 < n && (s[i+1] == '>' || s[i+1] == c) {
				op += string(s[i+1])
				i++
			}
			toks = append(toks, shTok{kind: tokRedir, text: op})
			i++
		default:
			cur.WriteByte(c)
			inWord = true
			i++
		}
	}
	flush()
	return toks
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// expandVar handles `$NAME`, `${NAME}`, `$IFS`, `${IFS}` and the positional
// no-ops `$1`..`$9`, `$@`, `$*` used to break token boundaries. Returns the
// index after the expansion, the replacement text (for known assignments),
// and whether the expansion acts as an unquoted field separator (IFS, $@, $*).
// Unknown names are kept literally so they still read as a word.
func (a *shellAnalyzer) expandVar(s string, i int, quoted bool) (next int, val string, split bool, ok bool) {
	if i+1 >= len(s) {
		return i, "", false, false
	}
	start := i + 1
	name := ""
	next = i
	if s[start] == '{' {
		end := strings.IndexByte(s[start+1:], '}')
		if end < 0 {
			return i, "", false, false
		}
		name = s[start+1 : start+1+end]
		next = start + 1 + end + 1
	} else {
		j := start
		for j < len(s) && isIdentByte(s[j]) {
			j++
		}
		if j == start {
			ch := s[start]
			if (ch >= '0' && ch <= '9') || ch == '@' || ch == '*' || ch == '?' || ch == '$' || ch == '!' || ch == '#' || ch == '-' {
				if (ch == '@' || ch == '*') && !quoted {
					return start + 1, "", true, true
				}
				return start + 1, "", false, true
			}
			return i, "", false, false
		}
		name = s[start:j]
		next = j
	}
	if name == "" {
		return i, "", false, false
	}
	if name == "IFS" {
		if quoted {
			return next, " ", false, true
		}
		return next, "", true, true
	}
	if v, found := a.vars[name]; found {
		if quoted {
			return next, v, false, true
		}
		return next, v, false, true
	}
	return next, s[i:next], false, true
}

// captureParen takes s[open]=='(' and returns the text inside the balanced
// parentheses plus the index just after the closing ')'.
func captureParen(s string, open int) (string, int) {
	depth := 0
	inSingle, inDouble := false, false
	for i := open; i < len(s); i++ {
		c := s[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			}
		case inDouble:
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
		case c == '\\' && i+1 < len(s):
			i++
		case c == '\'':
			inSingle = true
		case c == '"':
			inDouble = true
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return s[open+1 : i], i + 1
			}
		}
	}
	return s[open+1:], len(s)
}

// parseAnsiC decodes the body of $'...' (common escapes only) starting just
// after the opening quote and returns the value and the index after the close.
func parseAnsiC(s string, i int) (string, int) {
	var b strings.Builder
	for i < len(s) && s[i] != '\'' {
		if s[i] == '\\' && i+1 < len(s) {
			nxt := s[i+1]
			switch nxt {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '\\':
				b.WriteByte('\\')
			case '\'':
				b.WriteByte('\'')
			case '"':
				b.WriteByte('"')
			case 'x':
				if i+3 < len(s) {
					if v, ok := hexVal(s[i+2 : i+4]); ok {
						b.WriteByte(byte(v))
						i += 4
						continue
					}
				}
				b.WriteByte('x')
			case '0', '1', '2', '3', '4', '5', '6', '7':
				j := i + 1
				for j < len(s) && j < i+4 && s[j] >= '0' && s[j] <= '7' {
					j++
				}
				if v, ok := octalVal(s[i+1 : j]); ok {
					b.WriteByte(byte(v))
				}
				i = j
				continue
			default:
				b.WriteByte(nxt)
			}
			i += 2
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	if i < len(s) {
		i++ // closing quote
	}
	return b.String(), i
}

func hexVal(s string) (int, bool) {
	v := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		v *= 16
		switch {
		case c >= '0' && c <= '9':
			v += int(c - '0')
		case c >= 'a' && c <= 'f':
			v += int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v += int(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}

func octalVal(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	v := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '7' {
			return 0, false
		}
		v = v*8 + int(s[i]-'0')
	}
	return v, true
}

// isAssignment reports whether word looks like a shell variable assignment.
func isAssignment(word string) (string, string, bool) {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return "", "", false
	}
	name := word[:eq]
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9')) {
			return "", "", false
		}
	}
	return name, word[eq+1:], true
}

// evalSegment handles one simple command: strips redirection targets,
// records variable assignments and calls analyzeArgv on the remaining words.
func (a *shellAnalyzer) evalSegment(toks []shTok) {
	args := make([]string, 0, len(toks))
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind == tokRedir {
			if i+1 < len(toks) && toks[i+1].kind == tokWord {
				target := toks[i+1].text
				if isWriteRedir(t.text) && ddOfDiskRe.MatchString("of="+target) {
					a.hit(RuleRedirectDisk)
				}
				i++
			}
			continue
		}
		if t.kind == tokWord {
			args = append(args, t.text)
		}
	}
	if len(args) == 0 {
		return
	}
	a.analyzeArgv(args)
}

func isWriteRedir(op string) bool {
	return strings.HasPrefix(op, ">") && op != ">&"
}

// skipFlags advances past leading option words (and an optional fixed "options
// that take one argument" set) of a wrapper command.
func skipFlags(args []string, idx int, withArg map[string]bool) int {
	for idx < len(args) {
		t := args[idx]
		if t == "--" {
			return idx + 1
		}
		if len(t) > 1 && t[0] == '-' {
			idx++
			if withArg[t] && idx < len(args) {
				idx++
			}
			continue
		}
		if _, _, ok := isAssignment(t); ok {
			return idx
		}
		return idx
	}
	return idx
}

// analyzeArgv evaluates one command's argv: it skips wrapper prefixes
// (sudo/env/timeout/busybox/xargs/…), records assignment prefixes, recurses
// into shell -c / eval / find -exec, and matches the destructive rules on the
// effective command name.
func (a *shellAnalyzer) analyzeArgv(args []string) {
	idx := 0
	for idx < len(args) {
		if name, val, ok := isAssignment(args[idx]); ok {
			a.vars[name] = val
			idx++
			continue
		}
		base := path.Base(args[idx])
		switch base {
		case "sudo", "doas":
			idx++
			idx = skipFlags(args, idx, map[string]bool{
				"-u": true, "-g": true, "-C": true, "-p": true, "-h": true,
				"-r": true, "-t": true, "-T": true, "-U": true, "--user": true, "--group": true,
			})
			continue
		case "env":
			idx++
			idx = skipFlags(args, idx, map[string]bool{"-u": true, "-C": true, "-S": true, "--unset": true, "--chdir": true})
			continue
		case "command", "exec", "nohup", "builtin", "setsid", "time", "unbuffer", "caffeinate":
			idx++
			idx = skipFlags(args, idx, nil)
			continue
		case "nice":
			idx++
			idx = skipFlags(args, idx, map[string]bool{"-n": true, "--adjustment": true})
			continue
		case "ionice", "stdbuf", "chrt", "taskset":
			idx++
			idx = skipFlags(args, idx, map[string]bool{
				"-n": true, "-c": true, "-p": true, "-o": true, "-e": true, "-i": true,
			})
			continue
		case "timeout":
			idx++
			idx = skipFlags(args, idx, map[string]bool{"-s": true, "-k": true, "--signal": true, "--kill-after": true})
			if idx < len(args) {
				idx++ // duration
			}
			continue
		case "busybox":
			idx++
			idx = skipFlags(args, idx, nil)
			continue
		case "xargs":
			idx++
			idx = skipFlags(args, idx, map[string]bool{
				"-n": true, "-I": true, "-P": true, "-d": true, "-L": true,
				"-s": true, "-a": true, "-E": true, "--max-args": true, "--replace": true,
			})
			continue
		}
		break
	}
	if idx >= len(args) {
		return
	}
	argv := args[idx:]
	base := strings.TrimPrefix(path.Base(argv[0]), "\\")

	// Shell wrappers that carry a script argument: sh -c '…', eval '…', su -c '…'.
	if shellInterpreters[base] {
		for i := 1; i < len(argv); i++ {
			t := argv[i]
			if len(t) > 1 && t[0] == '-' && t[1] != '-' && strings.ContainsRune(t[1:], 'c') {
				if i+1 < len(argv) {
					a.scan(argv[i+1])
				}
				return
			}
			if !strings.HasPrefix(t, "-") {
				break
			}
		}
		return
	}
	if base == "eval" {
		a.scan(strings.Join(argv[1:], " "))
		return
	}
	if base == "su" || base == "runuser" || base == "flock" {
		for i := 1; i < len(argv); i++ {
			if argv[i] == "-c" || argv[i] == "--command" {
				if i+1 < len(argv) {
					a.scan(argv[i+1])
				}
				return
			}
		}
	}
	if base == "find" {
		for i := 1; i < len(argv); i++ {
			if argv[i] == "-exec" || argv[i] == "-execdir" || argv[i] == "-ok" || argv[i] == "-okdir" {
				j := i + 1
				for j < len(argv) && argv[j] != ";" && argv[j] != "+" {
					j++
				}
				if j > i+1 {
					a.analyzeArgv(argv[i+1 : j])
				}
				i = j
			}
		}
		return
	}
	if scriptInterpreters[base] {
		code := strings.Join(argv[1:], " ")
		if interpreterForkLoopRe.MatchString(code) {
			a.hit(RuleForkBomb)
		}
		return
	}

	switch {
	case base == "rm":
		if rmRecursiveForce(argv[1:]) {
			a.hit(RuleRmRF)
		}
	case base == "mkfs" || strings.HasPrefix(base, "mkfs."):
		a.hit(RuleMkfs)
	case base == "dd":
		for _, arg := range argv[1:] {
			if ddOfDiskRe.MatchString(arg) {
				a.hit(RuleDDDisk)
			}
		}
	case base == "chmod":
		if chmodRootRecursive(argv[1:]) {
			a.hit(RuleChmodRoot)
		}
	}
}

// rmRecursiveForce reports whether rm's arguments combine recursive and force
// in any spelling: -rf, -fr, -Rf, -r -f, --recursive --force, flags before or
// after the path, etc. A plain `rm -f file` or `rm -r dir` is not a hit.
func rmRecursiveForce(args []string) bool {
	rec, force := false, false
	for _, a := range args {
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "--") {
			switch a {
			case "--recursive":
				rec = true
			case "--force":
				force = true
			}
			continue
		}
		if len(a) > 1 && a[0] == '-' {
			for _, r := range a[1:] {
				if r == 'r' || r == 'R' {
					rec = true
				}
				if r == 'f' {
					force = true
				}
			}
		}
	}
	return rec && force
}

// chmodRootRecursive matches `chmod -R 777 /` (and symbolic world-writable
// equivalents) while ignoring chmod on any ordinary path.
func chmodRootRecursive(args []string) bool {
	rec := false
	mode := ""
	var targets []string
	afterDash := false
	for _, a := range args {
		if !afterDash && a == "--" {
			afterDash = true
			continue
		}
		if !afterDash && strings.HasPrefix(a, "--") {
			if a == "--recursive" {
				rec = true
			}
			continue
		}
		if !afterDash && len(a) > 1 && a[0] == '-' {
			for _, r := range a[1:] {
				if r == 'R' {
					rec = true
				}
			}
			continue
		}
		if mode == "" {
			mode = a
			continue
		}
		targets = append(targets, a)
	}
	if !rec || mode == "" || len(targets) == 0 {
		return false
	}
	worldWrite := mode == "777" || mode == "0777" || mode == "a=rwx" ||
		strings.Contains(mode, "a+w") || strings.Contains(mode, "o+w") || strings.Contains(mode, "a+rwx")
	if !worldWrite {
		return false
	}
	for _, t := range targets {
		if t == "/" || t == "/*" || t == "/." {
			return true
		}
	}
	return false
}

// compileRuleRegex validates a user-supplied extra-rule pattern.
func compileRuleRegex(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile(pattern)
}
