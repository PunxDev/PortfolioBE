// Package markdown renders author-supplied markdown to HTML.
package markdown

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

// The renderer stays in goldmark's default safe mode: raw HTML is dropped and
// dangerous link schemes are removed, so output can be injected into the page.
var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
)

func Render(source string) (string, error) {
	var buf bytes.Buffer
	if err := md.Convert([]byte(source), &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// Split turns markdown into plain text for formats such as JSON Resume. Each
// item of a top-level list becomes one highlight, and every other top-level
// block becomes a paragraph of the summary, separated by blank lines.
func Split(source string) (summary string, highlights []string) {
	src := []byte(source)
	doc := md.Parser().Parse(text.NewReader(src))
	var paras []string
	highlights = []string{}
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		if list, ok := n.(*ast.List); ok {
			for item := list.FirstChild(); item != nil; item = item.NextSibling() {
				if t := plain(item, src); t != "" {
					highlights = append(highlights, t)
				}
			}
			continue
		}
		if t := plain(n, src); t != "" {
			paras = append(paras, t)
		}
	}
	return strings.Join(paras, "\n\n"), highlights
}

// plain returns a node's text with markup removed and whitespace collapsed.
func plain(n ast.Node, src []byte) string {
	var b strings.Builder
	var walk func(ast.Node)
	walk = func(n ast.Node) {
		switch v := n.(type) {
		case *ast.Text:
			b.Write(v.Segment.Value(src))
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
			return
		case *ast.String:
			b.Write(v.Value)
			return
		case *ast.AutoLink:
			b.Write(v.Label(src))
			return
		case *ast.RawHTML, *ast.HTMLBlock:
			return // dropped, as the HTML renderer does
		case *ast.CodeBlock, *ast.FencedCodeBlock:
			lines := v.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				b.Write(seg.Value(src))
			}
			b.WriteByte(' ')
			return
		}
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			walk(c)
			if c.Type() == ast.TypeBlock {
				b.WriteByte(' ')
			}
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}
