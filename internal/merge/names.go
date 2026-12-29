package merge

import (
	"regexp"
	"strings"
)

// What a line of a file names. If a new line of each side gives one name in one
// block, or anywhere for a name that starts with "@", both cannot stay.

func matches(pattern string) func(string) []string {
	expression := regexp.MustCompile(pattern)
	return func(line string) []string {
		if m := expression.FindStringSubmatch(line); m != nil {
			return []string{"@" + bare(m[1])}
		}
		return nil
	}
}

func noNames(string) []string { return nil }

var setting = regexp.MustCompile(`^\s*(?:export\s+)?([\w.-]+(?: [\w.-]+)*)\s*(?:[=:]|\s\S)`)

func settingNames(line string) []string {
	if m := setting.FindStringSubmatch(line); m != nil {
		return []string{strings.ToLower(m[1])}
	}
	return nil
}

var (
	definition = regexp.MustCompile(`^\s*(?:(?:export|default|pub(?:\([^)]*\))?|public|private|protected|internal|static|async|abstract|final|override|open|sealed|data|unsafe|extern|inline)\s+)*` +
		`(?:func|function\*?|def|class|fn|interface|struct|enum(?:\s+class)?|trait|type|module|namespace|protocol|record|message|service|macro_rules!)\s+(?:\([^)]*?([\w.]+(?:\[[^\]]*\])?)\s*\)\s*)?([\w$.]+)`)
	created  = regexp.MustCompile("(?i)^\\s*(?:create\\s+(?:or\\s+replace\\s+)?(?:unique\\s+)?(table|index|view|type|function|trigger)|alter\\s+table\\s+(\\S+\\s+add)\\s+column)\\s+(?:if\\s+not\\s+exists\\s+)?([\\w.\"`]+)")
	rule     = regexp.MustCompile(`^\s*([.#&:*\w][^{}();=]*?)\s*\{[^{}()]*:[^{}]*\}\s*$`)
	route    = regexp.MustCompile(`^\s*@[\w.]+\(\s*["']/`)
	assigned = regexp.MustCompile(`^\s*((?:[\w<>\[\],.*?&]+\s+){0,4})(["']?)([\w$.-]+)["']?\??\s*(?:(?::=|[+?]?=)[^=>]|:(?:\s|$)|=$)`)
	method   = regexp.MustCompile(`^\s*((?:[\w<>\[\],.*?&]+\s+){0,5})([\w$]+)\s*\([^()]*\)(?:[^()]*[{:]\s*$|\s*\{)`)
	typed    = regexp.MustCompile("^\\s+[`\"]?(\\w+)[`\"]?\\s+[\\w*\\[\\].]+(?:\\(\\d+(?:,\\s*\\d+)?\\))?(?:\\s+(?:`.*`|[A-Za-z ]+))?,?\\s*$")
	numbered = regexp.MustCompile(`=\s*(\d+)\s*(?:\[.*\])?;\s*$`)
	keyword  = regexp.MustCompile(`^(?i:if|else|elif|for|while|switch|case|default|return|try|catch|except|finally|do|with|when|match|unless|until|go|defer|raise|throw|yield|await|import|from|package|use|using|new|delete|assert|break|continue|goto|echo|print|and|or|not|select|insert|update|set|where|join|on|order|group|run|copy|env|arg|label|export|then|fi|done|end|public|private|protected|lambda|in|is|let|var|const|self|this|super|true|false|null|none)$`)
	// Lines that belong to the one above or below.
	attached = regexp.MustCompile(`^\s*(?:@|#?\[|template\s*<|[)\]}]|[\w.]+\s*[({]$)`)
	imports  = regexp.MustCompile(`^\s*(?:import|from|use|using|#\s*include|require|export\s+\*)\b`)
	module   = regexp.MustCompile(`^\s*from\s.*?\simport\s|[\w$]+\s*(?:\.|::|/)|<[^<>]*>`)
	quotes   = regexp.MustCompile(`"[^"]*"|'[^']*'|\x60[^\x60]*\x60`)
	mapKey   = regexp.MustCompile(`^\s*("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')\s*:`)
	word     = regexp.MustCompile(`[\pL_$][\pL\d_$]*`)
	digits   = regexp.MustCompile(`\d+(?:[.,]\d+)*`)
)

// codeNames finds what a line of code names in its block: what it defines or
// imports, a key, a field, a variable, a method or the number of a field.
func codeNames(line string) (names []string) {
	if imports.MatchString(line) {
		for _, name := range word.FindAllString(module.ReplaceAllString(quotes.ReplaceAllString(line, ""), " "), -1) {
			if !importWord[name] {
				names = append(names, name)
			}
		}
		if attached.MatchString(line) {
			return names
		}
		return append(names, strings.Join(strings.Fields(line), " "))
	}
	if m := created.FindStringSubmatch(line); m != nil {
		return []string{strings.ToLower("@" + m[1] + m[2] + " " + m[3])}
	}
	if m := route.FindStringSubmatch(line); m != nil {
		return []string{"@" + strings.Join(strings.Fields(line), " ")}
	}
	if m := rule.FindStringSubmatch(line); m != nil {
		return []string{"rule " + m[1]}
	}
	first, _, _ := strings.Cut(strings.TrimSpace(line), " ")
	if m := definition.FindStringSubmatch(line); m != nil {
		names = append(names, strings.TrimPrefix(m[1]+"."+m[2], "."))
	} else if m := assigned.FindStringSubmatch(line); m != nil && !keyword.MatchString(m[3]) {
		names = append(names, m[3])
	} else if m := method.FindStringSubmatch(line); m != nil && !keyword.MatchString(m[2]) && !keyword.MatchString(strings.TrimSpace(m[1])) {
		names = append(names, m[2])
	} else if m := typed.FindStringSubmatch(line); m != nil && !keyword.MatchString(first) {
		names = append(names, m[1])
	}
	// Quoted keys can be keywords or paths. Keep them local to their block,
	// even when the key starts with @, and ignore the choice of quotes.
	if m := mapKey.FindStringSubmatch(line); m != nil {
		names = append(names, "key "+m[1][1:len(m[1])-1])
	}
	if m := numbered.FindStringSubmatch(line); m != nil && strings.Count(strings.TrimSpace(line), " ") >= 3 {
		names = append(names, "= "+m[1])
	}
	if attached.MatchString(line) {
		return names
	}
	return append(names, sameButNumbers(line)...)
}

var importWord = map[string]bool{"import": true, "from": true, "use": true, "using": true, "include": true, "require": true, "as": true, "type": true,
	"typeof": true, "static": true, "self": true, "export": true, "namespace": true}

// sameButNumbers is a line without its numbers: "gem x, 1.2" and "gem x, 1.3"
// say two things about one.
func sameButNumbers(line string) []string {
	line = strings.TrimSpace(line)
	if !digits.MatchString(line) || dated(line) || !word.MatchString(digits.ReplaceAllString(quotes.ReplaceAllString(line, "x"), "")) {
		return nil
	}
	return []string{"0" + digits.ReplaceAllString(line, "0")}
}

var pin = regexp.MustCompile(`^\s*(?:-\s+)?["']?([@\w][\w./@-]*?)["']?\s*(?:[=:]\s*(?:\{.*?version\s*=\s*)?["']?[\^~><=v]*\s*\d+\.|(?:\[[^\]]*\])?\s*(?:[=~!<>]=|[<>]|@\s*\d))`)

// pinNames finds the package that a line asks for in some version.
func pinNames(line string) []string {
	if m := pin.FindStringSubmatch(line); m != nil && !strings.EqualFold(m[1], "version") {
		return []string{"@" + bare(m[1])}
	}
	return nil
}

var (
	tag           = regexp.MustCompile(`<([A-Za-z][\w:.-]*)((?:[^<>"']|"[^"]*"|'[^']*')*)`)
	bareAttribute = regexp.MustCompile(`^\s*([\w:.@-]+)\s*=\s*["'{]`)
	attribute     = regexp.MustCompile(`\s(id|name|key|Include|xml:id|x:Name)\s*=\s*("[^"]*"|'[^']*')`)
)

// elementNames finds the ids and names of elements.
func elementNames(line string) (names []string) {
	if m := bareAttribute.FindStringSubmatch(line); m != nil {
		names = append(names, m[1]) // of the element above
	}
	for _, t := range tag.FindAllStringSubmatch(line, -1) {
		for _, a := range attribute.FindAllStringSubmatch(t[2], -1) {
			if a[1] == "name" || a[1] == "key" || a[1] == "Include" {
				names = append(names, t[1]+" "+a[2])
			} else {
				names = append(names, "@"+a[2])
			}
		}
	}
	return names
}

var (
	ordinal = regexp.MustCompile(`^([\pL_]*[-_#. ]?\d+(?:\.\d+)*)([.):\]]?)(?:[\s*_|:.)-]|$)`)
	numeral = regexp.MustCompile(`^(?:第[\d一二三四五六七八九十百零〇]+\pL|[一二三四五六七八九十百]+[、.．]|\(?[ivxlcIVXLC]+[.)]|[①-⑳]|\pL+ [A-Z\d](?:[:.)]|\s+[-–—]|$)|§\s?\d[\d.]*)`)
	defines = regexp.MustCompile(`\\(?:label|bibitem|newcommand|def)\s*\{?\\?([^{}\\]+)`)
	target  = regexp.MustCompile(`^ {0,3}\[([^\]]+)\]:`)
)

// noteNames finds the number, the label or the title that a line of notes starts with.
func (j *job) noteNames(line string, level int) (names []string) {
	if m := target.FindStringSubmatch(line); m != nil {
		return []string{"@" + strings.ToLower(m[1])}
	}
	for _, m := range defines.FindAllStringSubmatch(line, -1) {
		names = append(names, "@"+m[1])
	}
	rest := strings.TrimLeft(line[len(mark.FindString(line)):], "[(#")
	if m := numeral.FindString(rest); m != "" {
		names = append(names, strings.ToLower(m))
	}
	if level > 0 && level < labelLevel {
		names = append(names, titled(strings.ToLower(line)))
	}
	if name := number(rest, level > 0 || len(rest) < len(strings.TrimSpace(line))); name != "" {
		names = append(names, name)
	}
	if m := label.FindStringSubmatch(rest); m != nil && !dated(rest) && !strings.Contains(m[1], ". ") {
		names = append(names, strings.ToLower(strings.TrimSpace(m[1])))
	}
	return names
}

// number is what a line counts itself as, such as "3.", "T3" or "ADR-2".
// Marked lines are titles and entries of lists.
func number(rest string, marked bool) string {
	m := ordinal.FindStringSubmatch(rest)
	if m == nil || dated(rest) || m[2] == "" && !marked {
		return ""
	}
	return strings.ToLower(m[1])
}

var (
	moment = regexp.MustCompile(`^[\s|>*_#+\[("-]*(?:\[[ xX]\]\s*)?(\d{4}[-/.]\d\d?[-/.]\d\d?|\d\d?:\d\d(?::\d\d)?|\d\d?[./]\d\d?[./]\d{2,4})(?:[T ,|_*]*(\d\d?:\d\d(?::\d\d)?))?`)
	mark   = regexp.MustCompile(`^[\s|>*_#+-]*(?:\[[ xX]\]\s*)?[*_]*`)
	// A name that an entry starts with: "Status:", "**Status** -", "Task 3)".
	label = regexp.MustCompile(`^([\pL\d][^:=–—|]{0,40}?)[*_]*(?:[:=–—|)]|\s-\s)`)
)

func dated(line string) bool { return moment.MatchString(line) }

// bare is a name without the ways to write it.
func bare(name string) string {
	name = same(name)
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune("-_. ", r) {
			return -1
		}
		return r
	}, name)
}

// words are the words of a text. Numbers keep what is written to them, as in
// "ADR-2", and dates are left out.
func words(text string) map[string]bool {
	all := map[string]bool{}
	for _, word := range token.FindAllString(strings.ToLower(text), -1) {
		if word = strings.TrimRight(word, ".,:/_+-"); word != "" && !dated(word) {
			all[word] = true
		}
	}
	return all
}

func shared(x, y map[string]bool) (n int) {
	if len(x) > len(y) {
		x, y = y, x
	}
	for word := range x {
		if y[word] {
			n++
		}
	}
	return n
}
