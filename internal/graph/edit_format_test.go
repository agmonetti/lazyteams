package graph

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseEditableText(t *testing.T) {
	mention := `<readonly><span itemtype="http://schema.skype.com/Mention" itemscope itemid="0">Bob</span></readonly>`
	tests := []struct {
		name, in, want string
		formatted      bool
	}{
		{"paragraph", "<p>Hello</p>", "Hello", false},
		{"line break", "<p>a<br>b</p>", "a\nb", false},
		{"raw newlines around br", "<p>a<br>\n\nb\n<br />\r\nc</p>", "a\nb\nc", false},
		{"blank line", "<p>a<br>\n<br>\nb</p>", "a\n\nb", false},
		{"paragraphs", "<p>a</p>\n<p class=\"x\">b</p>\n<p>&nbsp;</p>\n<p>c</p>", "a\nb\n\nc", false},
		{"nested divs", "<div><div>a</div><div>b</div></div>", "a\nb", false},
		{"entities", "<p>&#34;a&#39; &amp;lt; &amp; &gt;</p>", "\"a' &lt; & >", false},
		{"mention", "<p>Hi " + mention + "<br>bye</p>", "Hi @Bob\nbye", false},
		{"plain text keeps symbols", "<p>2 ** 3, snake_case, [x]</p>", "2 ** 3, snake_case, [x]", false},
		{"emoji", `<p>hola <img itemtype="http://schema.skype.com/Emoji" alt="🙂"></p>`, "hola 🙂", false},
		{"styles", "<p>a <strong>b</strong> <em>c</em> <s>d</s> <u>e</u> <code>f_g</code></p>", "a **b** _c_ ~~d~~ ++e++ `f_g`", true},
		{"spaces inside a style", "<p>a<b> b </b>c</p>", "a **b** c", true},
		{"style across lines", "<p><b>a<br>b</b></p>", "**a**\n**b**", true},
		{"nested styles", "<p><b>a <i>b</i></b></p>", "**a _b_**", true},
		{"link", `<p>see <a href="https://x.com/a_b">docs</a></p>`, "see [docs](https://x.com/a_b)", true},
		{"bare link", `<p>see <a href="https://x.com/a_b">https://x.com/a_b</a>.</p>`, "see https://x.com/a_b.", true},
		{"lists", "<ul><li>a</li><li><p>b</p></li></ul><ol><li>c</li><li>d</li></ol>", "- a\n- b\n1. c\n2. d", true},
		{"heading and quote", "<h2>t</h2><blockquote><p>q</p></blockquote><p>x</p>", "## t\n> q\nx", true},
		{"literal symbols are escaped", "<p><b>x</b> snake_case ** [y]</p>", `**x** snake\_case \** \[y\]`, true},
		{"literal prefix is escaped", "<p><b>x</b><br>- a<br>1. b</p>", "**x**\n\\- a\n1\\. b", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseEditable(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != tt.want || got.Formatted != tt.formatted {
				t.Errorf("got %q (formatted %v), want %q (%v)", got.Text, got.Formatted, tt.want, tt.formatted)
			}
			for _, l := range got.Lost {
				if !strings.HasPrefix(l, "mentions") {
					t.Errorf("reports losing %q", l)
				}
			}
			// Saving without changes must give the same message back.
			again, err := ParseEditable(got.html())
			if err != nil || again.Text != got.Text || again.Formatted != got.Formatted {
				t.Errorf("after saving: %q (%v) from %q", again.Text, err, got.html())
			}
		})
	}
}

func TestEditedMarkupToHTML(t *testing.T) {
	tests := map[string]string{
		"**a** & <b>":              "<p><strong>a</strong> &amp; &lt;b&gt;</p>",
		"a\n\nb":                   "<p>a<br><br>b</p>",
		"- a\n- **b**\nc":          "<ul><li>a</li><li><strong>b</strong></li></ul><p>c</p>",
		"[d_o_cs](https://x.com)":  `<p><a href="https://x.com">d_o_cs</a></p>`,
		"https://x.com/a?b=1&c=2":  `<p><a href="https://x.com/a?b=1&amp;c=2">https://x.com/a?b=1&amp;c=2</a></p>`,
		"2 ** 3 ** 4, a_b_c, `**`": "<p>2 ** 3 ** 4, a_b_c, <code>**</code></p>",
		"[x](javascript:alert(1))": "<p>[x](javascript:alert(1))</p>",
		"**open":                   "<p>**open</p>",
	}
	for in, want := range tests {
		if got := (EditableMessage{Text: in, Formatted: true}).html(); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}

func TestParseEditableKeepsQuoteAndWarns(t *testing.T) {
	quote := `<blockquote itemscope="" itemtype="http://schema.skype.com/Reply" itemid="1"><strong>Ana</strong><p itemprop="preview">hola</p></blockquote>`
	got, err := ParseEditable(quote + `<p style="color:red; font-size:inherit">chau</p>`)
	if err != nil || got.Text != "chau" || got.html() != quote+"<p>chau</p>" {
		t.Fatalf("got %+v, %v, html %q", got, err, got.html())
	}
	if !reflect.DeepEqual(got.Lost, []string{"text colors and sizes"}) {
		t.Errorf("Lost = %q", got.Lost)
	}
}

func TestParseEditableRefusesUnsupported(t *testing.T) {
	for _, in := range []string{
		"<table><tr><td>x</td></tr></table>", "<pre>x</pre>", `<attachment id="1"></attachment>`,
		"<ul><li>a<ul><li>b</li></ul></li></ul>", "<ul><li>a<br>b</li></ul>",
	} {
		if got, err := ParseEditable(in); err == nil {
			t.Errorf("%q accepted as %q", in, got.Text)
		}
	}
}

func FuzzEditRoundTrip(f *testing.F) {
	f.Add("a **b** _c_", "x_y", uint8(3))
	f.Add("- 1. `", "\\*", uint8(17))
	f.Fuzz(func(t *testing.T, a, b string, style uint8) {
		lines := []editLine{{linePlain, []span{{text: a}, {text: b, style: spanStyle(style & 31)}, {text: a}}}}
		raw := "<p>" + spansHTML(lines[0].spans) + "</p>"
		msg, err := ParseEditable(raw)
		if err != nil || len(msg.Lost) > 0 {
			return // refused or warned about, never silent
		}
		again, err := ParseEditable(msg.html())
		if err != nil || strings.TrimSpace(again.Text) != strings.TrimSpace(msg.Text) {
			t.Fatalf("%q -> %q -> %q -> %q (%v)", raw, msg.Text, msg.html(), again.Text, err)
		}
	})
}
