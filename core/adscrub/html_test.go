package adscrub

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHTMLToText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain text unchanged", "A lone astronaut must save the earth.", "A lone astronaut must save the earth."},
		{"plain text keeps line breaks", "First paragraph.\r\n\r\n\r\nSecond  paragraph.\nThird line.", "First paragraph.\n\nSecond paragraph.\nThird line."},
		{"plain text decodes entities", "Chris Riddell &amp; Paul Stewart &copy; 2001", "Chris Riddell & Paul Stewart © 2001"},
		{"plain text with less-than is not HTML", "If a < b and b > c then a < c.", "If a < b and b > c then a < c."},
		{"paragraphs become blank lines", "<p>One.</p><p>Two.</p>", "One.\n\nTwo."},
		{"whitespace between paragraphs ignored", "<p>One.</p> \n <p>Two.</p>", "One.\n\nTwo."},
		{"single br is a newline", "Line one<br>Line two", "Line one\nLine two"},
		{"self-closing br", "Line one<br />Line two", "Line one\nLine two"},
		{"br runs collapse to one blank line", "<p><b>Brought to you by Penguin.</b><br /><br /><br />Fourteen-year-old Quint</p>", "Brought to you by Penguin.\n\nFourteen-year-old Quint"},
		{"inline tags stripped and spaces folded", "<p><b>THE #1 </b><b><i> NEW YORK TIMES </i></b><b> BESTSELLER</b></p>", "THE #1 NEW YORK TIMES BESTSELLER"},
		{"named and numeric entities", "<p>Caf&eacute; &#8212; &#x2019;s &lt;3 &quot;q&quot; &nbsp;x</p>", "Café — ’s <3 \"q\" x"},
		{"nbsp folds into one space", "<p>a&nbsp;&nbsp;&nbsp;b</p>", "a b"},
		{"list items get dash prefix", "<p>You will learn:</p><ul><li>How to <b>focus</b></li><li>Why habits matter</li></ul>", "You will learn:\n\n- How to focus\n- Why habits matter"},
		{"headings are paragraphs", "<h2>About the author</h2>Jane is a writer.", "About the author\n\nJane is a writer."},
		{"script and style dropped", "<style>p{color:red}</style><p>Text</p><script>alert(1)</script>", "Text"},
		{"comments dropped", "<p>Visible<!-- hidden --> text</p>", "Visible text"},
		{"links keep their text only", `<p>Read <a href="https://example.test">the blog</a>.</p>`, "Read the blog."},
		{"unclosed tags tolerated", "<p>One<p>Two <b>bold", "One\n\nTwo bold"},
		{"leading and trailing breaks trimmed", "<br><br><p>  Body  </p><br><br>", "Body"},
		{"div blocks", "<div>Part one</div><div>Part two</div>", "Part one\n\nPart two"},
		{"uppercase tags", "<P>One</P><BR>Two", "One\n\nTwo"},
		{"invalid entity left as text", "<p>AT&T &bogus; deal</p>", "AT&T &bogus; deal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, HTMLToText(tt.in))
		})
	}
}

func TestHTMLToText_RecordedAudnexusSummary(t *testing.T) {
	// trimmed from the recorded B0032N8H5C response (core/sources/audnexus/testdata)
	in := `<p><b>Brought to you by Penguin.</b><br /><br /><br />Fourteen-year-old Quint Verginix is the only remaining son of famous sky-pirate Wind Jackal.<br /><br /><b>The Curse of the Gloamglozer</b> is the first book of the Quint Saga - first trilogy in <i>The Edge Chronicles</i>.<br /><br /><br />&copy; Chris Riddell &amp; Paul Stewart 2001 (P) Penguin Audio 2008</p>`
	want := "Brought to you by Penguin.\n\n" +
		"Fourteen-year-old Quint Verginix is the only remaining son of famous sky-pirate Wind Jackal.\n\n" +
		"The Curse of the Gloamglozer is the first book of the Quint Saga - first trilogy in The Edge Chronicles.\n\n" +
		"© Chris Riddell & Paul Stewart 2001 (P) Penguin Audio 2008"
	assert.Equal(t, want, HTMLToText(in))
}
