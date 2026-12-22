package graph

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Editing happens in a plain text box, so a message body goes from HTML to text
// and back. Both directions go through the same list of lines, which lets
// ParseEditable check that nothing it promises to keep is lost on the way.

// EditableMessage is a message body split into what can be edited as text and
// what is kept as is.
type EditableMessage struct {
	Text       string
	Formatted  bool     // Text uses the markup described by EditMarkupHelp
	Quote      string   // quoted reply, as HTML
	Images     []string // <img> elements
	ImagesLast bool     // the images come after the text
	Lost       []string // what saving would drop, for warning the user
}

// EditMarkupHelp describes the markup of a formatted message.
const EditMarkupHelp = "**bold** _italic_ ~~strike~~ ++underline++ `code` [text](url)"

type spanStyle uint8

const (
	styleBold spanStyle = 1 << iota
	styleUnderline
	styleStrike
	styleItalic
	styleCode
)

type span struct {
	text  string
	style spanStyle
	href  string
}

type lineKind uint8

const (
	linePlain lineKind = iota
	lineBullet
	lineNumber
	lineQuote
	lineH1
	lineH2
	lineH3
)

type editLine struct {
	kind  lineKind
	spans []span
}

// inlineMarkup is ordered from the outermost to the innermost marker.
var inlineMarkup = []struct {
	style spanStyle
	mark  string
	tag   string
}{
	{styleBold, "**", "strong"},
	{styleUnderline, "++", "u"},
	{styleStrike, "~~", "s"},
	{styleItalic, "_", "em"},
	{styleCode, "`", "code"},
}

var (
	bareURL      = regexp.MustCompile(`^https?://[^\s<>]*[^\s<>.,;:!?'")\]*_~+` + "`" + `]`)
	numberedLine = regexp.MustCompile(`^\d+\. `)
	amsObjectID  = regexp.MustCompile(`/v1/objects/([^/"?]+)`)
)

// ParseEditable prepares a message body for editing. It fails when the message
// has content that cannot be represented as text, such as a table.
func ParseEditable(raw string) (EditableMessage, error) {
	nodes, err := html.ParseFragment(strings.NewReader(raw), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return EditableMessage{}, err
	}
	r := editReader{lost: map[string]bool{}}
	for _, n := range nodes {
		r.walk(n, span{})
	}
	if r.unsupported != "" {
		return EditableMessage{}, fmt.Errorf("messages with %s can only be edited in Teams", r.unsupported)
	}
	r.endBlock()

	lines := trimLines(r.lines)
	msg := EditableMessage{Quote: r.quote, Images: r.images, ImagesLast: r.imagesLast}
	for _, l := range lines {
		if l.kind != linePlain {
			msg.Formatted = true
		}
		for _, s := range l.spans {
			if s.style != 0 || s.href != "" {
				msg.Formatted = true
			}
		}
	}
	if msg.Formatted {
		msg.Text = writeMarkup(lines)
		if !sameLines(lines, parseMarkup(msg.Text)) {
			r.lose("some formatting")
		}
	} else {
		msg.Text = plainText(lines)
	}
	msg.Lost = r.lostOrder
	return msg, nil
}

type editReader struct {
	lines       []editLine
	cur         []span
	kind        lineKind
	listDepth   int
	listKind    lineKind
	quote       string
	images      []string
	imagesLast  bool
	lost        map[string]bool
	lostOrder   []string
	unsupported string
}

func (r *editReader) lose(what string) {
	if !r.lost[what] {
		r.lost[what] = true
		r.lostOrder = append(r.lostOrder, what)
	}
}

func (r *editReader) endLine() {
	r.lines = append(r.lines, editLine{kind: r.kind, spans: trimSpans(r.cur)})
	r.cur = nil
}

// endBlock ends the current line only if it has content, so nested blocks do
// not add empty lines.
func (r *editReader) endBlock() {
	for _, s := range r.cur {
		if strings.Trim(s.text, " ") != "" {
			r.endLine()
			return
		}
	}
	r.cur = nil
}

func (r *editReader) text(s string, st span) {
	// Whitespace collapses in HTML, except for non-breaking spaces.
	var b strings.Builder
	space := len(r.cur) == 0 || strings.HasSuffix(r.cur[len(r.cur)-1].text, " ")
	for _, c := range s {
		if c == ' ' || c == '\n' || c == '\r' || c == '\t' {
			if !space {
				b.WriteByte(' ')
			}
			space = true
			continue
		}
		space = false
		b.WriteRune(c)
	}
	if b.Len() > 0 {
		st.text = b.String()
		r.cur = append(r.cur, st)
	}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func outerHTML(n *html.Node) string {
	var b strings.Builder
	_ = html.Render(&b, n)
	return b.String()
}

func (r *editReader) children(n *html.Node, st span) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		r.walk(c, st)
	}
}

func (r *editReader) block(n *html.Node, st span, kind lineKind) {
	r.endBlock()
	outer := r.kind
	if kind != linePlain {
		if outer != linePlain {
			r.unsupported = "nested lists or quotes"
		}
		r.kind = kind
	}
	r.children(n, st)
	r.endBlock()
	r.kind = outer
}

func (r *editReader) walk(n *html.Node, st span) {
	if n.Type == html.TextNode {
		r.text(n.Data, st)
		return
	}
	if n.Type != html.ElementNode {
		return
	}
	r.checkStyle(n)
	switch n.Data {
	case "br":
		r.endLine()
	case "p", "div":
		r.block(n, st, linePlain)
	case "strong", "b":
		st.style |= styleBold
		r.children(n, st)
	case "em", "i":
		st.style |= styleItalic
		r.children(n, st)
	case "u", "ins":
		st.style |= styleUnderline
		r.children(n, st)
	case "s", "strike", "del":
		st.style |= styleStrike
		r.children(n, st)
	case "code":
		st.style |= styleCode
		r.children(n, st)
	case "a":
		if href := attr(n, "href"); strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "mailto:") {
			st.href = href
		}
		r.children(n, st)
	case "span":
		if strings.HasSuffix(attr(n, "itemtype"), "/Mention") {
			// The name is kept, but the edit no longer notifies the person.
			r.lose("mentions (the names stay as text)")
			name := strings.TrimPrefix(textContent(n), "@")
			r.text("@"+name, st)
			return
		}
		r.children(n, st)
	case "readonly", "at", "font", "tbody":
		r.children(n, st)
	case "ul", "ol":
		if r.listDepth > 0 {
			r.unsupported = "nested lists or quotes"
			return
		}
		r.endBlock()
		outer := r.listKind
		r.listKind = lineBullet
		if n.Data == "ol" {
			r.listKind = lineNumber
		}
		r.listDepth++
		r.children(n, st)
		r.listDepth--
		r.listKind = outer
	case "li":
		kind := r.listKind
		if kind == linePlain {
			kind = lineBullet
		}
		before := len(r.lines)
		r.block(n, st, kind)
		if len(r.lines) > before+1 {
			r.unsupported = "list items of several lines"
		}
	case "h1":
		r.block(n, st, lineH1)
	case "h2":
		r.block(n, st, lineH2)
	case "h3":
		r.block(n, st, lineH3)
	case "blockquote":
		if strings.HasSuffix(attr(n, "itemtype"), "/Reply") {
			r.endBlock()
			r.quote += outerHTML(n)
			return
		}
		r.block(n, st, lineQuote)
	case "img", "emoji":
		if alt := attr(n, "alt"); alt != "" && (n.Data == "emoji" || strings.HasSuffix(attr(n, "itemtype"), "/Emoji")) {
			r.text(alt, st)
			return
		}
		if n.Data == "emoji" {
			return
		}
		if len(r.images) == 0 {
			r.imagesLast = len(trimLines(r.lines)) > 0 || len(trimSpans(r.cur)) > 0
		}
		r.images = append(r.images, outerHTML(n))
	case "table":
		r.unsupported = "tables"
	case "pre", "codeblock":
		r.unsupported = "code blocks"
	case "attachment":
		r.unsupported = "cards or attachments"
	case "video", "audio", "iframe", "object", "embed":
		r.unsupported = "embedded media"
	default:
		r.lose("<" + n.Data + "> formatting")
		r.children(n, st)
	}
}

// checkStyle notes the inline styles that have no markup. Teams writes neutral
// ones, such as "font-size:inherit", all the time.
func (r *editReader) checkStyle(n *html.Node) {
	if n.Data == "img" {
		return
	}
	for _, decl := range strings.Split(attr(n, "style"), ";") {
		prop, value, _ := strings.Cut(decl, ":")
		value = strings.TrimSpace(strings.ToLower(value))
		if value == "" || value == "inherit" || value == "initial" || value == "transparent" {
			continue
		}
		switch strings.TrimSpace(strings.ToLower(prop)) {
		case "color", "background", "background-color", "font-size":
			r.lose("text colors and sizes")
		}
	}
	if n.Data == "font" && (attr(n, "color") != "" || attr(n, "size") != "") {
		r.lose("text colors and sizes")
	}
}

func textContent(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(textContent(c))
	}
	return b.String()
}

// trimSpans removes the whitespace at both ends of a line, turns non-breaking
// spaces into regular ones and drops styles from the spaces around styled text,
// where they are invisible and have no markup.
func trimSpans(spans []span) []span {
	var out []span
	add := func(s span) {
		if s.text == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].style == s.style && out[n-1].href == s.href {
			out[n-1].text += s.text
			return
		}
		out = append(out, s)
	}
	for _, s := range spans {
		s.text = strings.ReplaceAll(s.text, "\u00a0", " ")
		if strings.Trim(s.text, " ") == "" {
			s.style, s.href = 0, ""
		}
		add(s)
	}
	for len(out) > 0 {
		if out[0].text = strings.TrimLeft(out[0].text, " "); out[0].text != "" {
			break
		}
		out = out[1:]
	}
	for len(out) > 0 {
		last := &out[len(out)-1]
		if last.text = strings.TrimRight(last.text, " "); last.text != "" {
			break
		}
		out = out[:len(out)-1]
	}
	return out
}

func trimLines(lines []editLine) []editLine {
	for len(lines) > 0 && len(lines[0].spans) == 0 {
		lines = lines[1:]
	}
	for len(lines) > 0 && len(lines[len(lines)-1].spans) == 0 {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func plainText(lines []editLine) string {
	out := make([]string, len(lines))
	for i, l := range lines {
		for _, s := range l.spans {
			out[i] += s.text
		}
	}
	return strings.Join(out, "\n")
}

type styledRune struct {
	r     rune
	style spanStyle
	href  string
}

func flatten(l editLine) []styledRune {
	var out []styledRune
	for _, s := range l.spans {
		for _, c := range s.text {
			if c == ' ' {
				out = append(out, styledRune{r: c})
				continue
			}
			out = append(out, styledRune{c, s.style, s.href})
		}
	}
	return out
}

func sameLines(a, b []editLine) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := flatten(a[i]), flatten(b[i])
		if a[i].kind != b[i].kind || len(x) != len(y) {
			return false
		}
		for j := range x {
			if x[j] != y[j] {
				return false
			}
		}
	}
	return true
}

// --- lines to markup ---

func linePrefix(kind lineKind, number int) string {
	switch kind {
	case lineBullet:
		return "- "
	case lineNumber:
		return fmt.Sprintf("%d. ", number)
	case lineQuote:
		return "> "
	case lineH1:
		return "# "
	case lineH2:
		return "## "
	case lineH3:
		return "### "
	}
	return ""
}

func writeMarkup(lines []editLine) string {
	out := make([]string, len(lines))
	number := 0
	for i, l := range lines {
		number++
		if l.kind != lineNumber {
			number = 0
		}
		text := writeInline(l.spans, 0)
		if l.kind == linePlain {
			// Text that merely looks like a list item or a heading.
			if kind, _ := cutPrefix(text); kind != linePlain {
				if numberedLine.MatchString(text) {
					text = strings.Replace(text, ".", `\.`, 1)
				} else {
					text = `\` + text
				}
			}
		}
		out[i] = linePrefix(l.kind, number) + text
	}
	return strings.Join(out, "\n")
}

// writeInline writes spans from the given level: links first, then each marker.
func writeInline(spans []span, level int) string {
	if level > len(inlineMarkup) {
		var b strings.Builder
		for _, s := range spans {
			if s.style&styleCode != 0 {
				b.WriteString(s.text)
			} else {
				b.WriteString(escapeMarkup(s.text))
			}
		}
		return b.String()
	}
	key := func(s span) string {
		if level == 0 {
			return s.href
		}
		if s.style&inlineMarkup[level-1].style != 0 {
			return "x"
		}
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(spans); {
		j := i
		for j < len(spans) && key(spans[j]) == key(spans[i]) {
			j++
		}
		group := spans[i:j]
		i = j
		if key(group[0]) == "" {
			b.WriteString(writeInline(group, level+1))
			continue
		}
		if level == 0 {
			href := group[0].href
			if len(group) == 1 && group[0].style == 0 && group[0].text == href && bareURL.FindString(href) == href {
				b.WriteString(href)
				continue
			}
			href = strings.NewReplacer("(", "%28", ")", "%29", " ", "%20").Replace(href)
			b.WriteString("[" + writeInline(group, level+1) + "](" + href + ")")
			continue
		}
		// Markers must touch the text, so leave outer spaces outside.
		inner := writeInline(group, level+1)
		core := strings.Trim(inner, " ")
		if core == "" {
			b.WriteString(inner)
			continue
		}
		at := strings.Index(inner, core)
		mark := inlineMarkup[level-1].mark
		b.WriteString(inner[:at] + mark + core + mark + inner[at+len(core):])
	}
	return b.String()
}

func escapeMarkup(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if url := bareURL.FindString(s[i:]); url != "" {
			b.WriteString(url)
			i += len(url)
			continue
		}
		rest := s[i:]
		if strings.ContainsRune("\\`[]_", rune(s[i])) || strings.HasPrefix(rest, "**") || strings.HasPrefix(rest, "++") || strings.HasPrefix(rest, "~~") {
			b.WriteByte('\\')
		}
		_, size := utf8.DecodeRuneInString(rest)
		b.WriteString(rest[:size])
		i += size
	}
	return b.String()
}

// --- markup to lines ---

func cutPrefix(text string) (lineKind, string) {
	for _, p := range []struct {
		prefix string
		kind   lineKind
	}{{"- ", lineBullet}, {"> ", lineQuote}, {"# ", lineH1}, {"## ", lineH2}, {"### ", lineH3}} {
		if rest, ok := strings.CutPrefix(text, p.prefix); ok {
			return p.kind, rest
		}
	}
	if m := numberedLine.FindString(text); m != "" {
		return lineNumber, text[len(m):]
	}
	return linePlain, text
}

func parseMarkup(text string) []editLine {
	var lines []editLine
	for _, l := range strings.Split(text, "\n") {
		kind, rest := cutPrefix(l)
		lines = append(lines, editLine{kind, trimSpans(parseInline(rest, span{}))})
	}
	return lines
}

func parseInline(s string, st span) []span {
	var out []span
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			t := st
			t.text = plain.String()
			out = append(out, t)
			plain.Reset()
		}
	}
	prev := rune(' ')
scan:
	for i := 0; i < len(s); {
		rest := s[i:]
		if rest[0] == '\\' && len(rest) > 1 && strings.ContainsRune("\\`[]_*+~-#>.", rune(rest[1])) {
			plain.WriteByte(rest[1])
			prev = rune(rest[1])
			i += 2
			continue
		}
		if st.href == "" {
			if url := bareURL.FindString(rest); url != "" && !isWordRune(prev) {
				flush()
				t := st
				t.text, t.href = url, url
				out = append(out, t)
				prev = 'x'
				i += len(url)
				continue
			}
			if label, href, size := cutLink(rest); size > 0 {
				flush()
				t := st
				t.href = href
				out = append(out, parseInline(label, t)...)
				prev = ')'
				i += size
				continue
			}
		}
		for _, m := range inlineMarkup {
			if st.style&m.style != 0 || !strings.HasPrefix(rest, m.mark) || (m.style == styleItalic && isWordRune(prev)) {
				continue
			}
			end := findClosing(rest, m.mark)
			if end < 0 {
				continue
			}
			flush()
			t := st
			t.style |= m.style
			inner := rest[len(m.mark):end]
			if m.style == styleCode {
				t.text = inner
				out = append(out, t)
			} else {
				out = append(out, parseInline(inner, t)...)
			}
			prev = '*'
			i += end + len(m.mark)
			continue scan
		}
		c, size := utf8.DecodeRuneInString(rest)
		plain.WriteString(rest[:size])
		prev = c
		i += size
	}
	flush()
	return out
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// findClosing returns the position of the marker that closes the one s starts
// with, or -1. Markers have to touch the text they surround.
func findClosing(s, mark string) int {
	if len(s) <= len(mark) || s[len(mark)] == ' ' {
		return -1
	}
	for i := len(mark); i < len(s); i++ {
		if mark != "`" {
			if s[i] == '\\' {
				i++
				continue
			}
			if url := bareURL.FindString(s[i:]); url != "" {
				i += len(url) - 1
				continue
			}
		}
		if i == len(mark) || !strings.HasPrefix(s[i:], mark) || s[i-1] == ' ' {
			continue
		}
		if mark == "_" {
			if next, _ := utf8.DecodeRuneInString(s[i+1:]); i+1 < len(s) && isWordRune(next) {
				continue
			}
		}
		return i
	}
	return -1
}

// cutLink parses a [label](url) at the start of s.
func cutLink(s string) (label, href string, size int) {
	if s[0] != '[' {
		return "", "", 0
	}
	for i := 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] != ']' {
			continue
		}
		if !strings.HasPrefix(s[i:], "](") {
			return "", "", 0
		}
		url, _, ok := strings.Cut(s[i+2:], ")")
		if !ok || i == 1 || strings.Contains(url, " ") ||
			!(strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "mailto:")) {
			return "", "", 0
		}
		return s[1:i], url, i + 2 + len(url) + 1
	}
	return "", "", 0
}

// --- lines to HTML ---

func spansHTML(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		open, end := "", ""
		if s.href != "" {
			open, end = `<a href="`+html.EscapeString(s.href)+`">`, "</a>"
		}
		for _, m := range inlineMarkup {
			if s.style&m.style != 0 {
				open += "<" + m.tag + ">"
				end = "</" + m.tag + ">" + end
			}
		}
		b.WriteString(open + html.EscapeString(s.text) + end)
	}
	return b.String()
}

func markupToHTML(text string) string {
	lines := parseMarkup(text)
	var b strings.Builder
	for i := 0; i < len(lines); {
		kind := lines[i].kind
		var items []string
		for ; i < len(lines) && lines[i].kind == kind; i++ {
			items = append(items, spansHTML(lines[i].spans))
		}
		switch kind {
		case lineBullet, lineNumber:
			tag := "ul"
			if kind == lineNumber {
				tag = "ol"
			}
			b.WriteString("<" + tag + "><li>" + strings.Join(items, "</li><li>") + "</li></" + tag + ">")
		case lineH1, lineH2, lineH3:
			for _, item := range items {
				b.WriteString(fmt.Sprintf("<h%d>%s</h%[1]d>", kind-lineH1+1, item))
			}
		default:
			if items[len(items)-1] == "" {
				items[len(items)-1] = "&nbsp;" // a trailing <br> is not shown
			}
			body := "<p>" + strings.Join(items, "<br>") + "</p>"
			if kind == lineQuote {
				body = "<blockquote>" + body + "</blockquote>"
			}
			b.WriteString(body)
		}
	}
	return b.String()
}

func (e EditableMessage) html() string {
	var images string
	for _, img := range e.Images {
		images += "<p>" + img + "</p>"
	}
	var text string
	switch {
	case strings.TrimSpace(e.Text) == "" && images != "":
	case e.Formatted:
		text = markupToHTML(e.Text)
	default:
		text = "<p>" + textToHTML(e.Text) + "</p>"
	}
	if e.ImagesLast {
		return e.Quote + text + images
	}
	return e.Quote + images + text
}

// amsReferences lists the uploaded objects the images point to.
func (e EditableMessage) amsReferences() []string {
	var refs []string
	for _, img := range e.Images {
		if m := amsObjectID.FindStringSubmatch(img); m != nil {
			refs = append(refs, m[1])
		}
	}
	return refs
}
