package markdown

import (
	"reflect"
	"testing"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		name, in, summary string
		highlights        []string
	}{
		{"empty", "", "", []string{}},
		{"bullets only", "- Built **things**\n- Led [a team](https://x.example)\n", "", []string{"Built things", "Led a team"}},
		{
			"mixed",
			"Owned the `billing` service.\nAlso on call.\n\n* Cut costs by 30%\n  across regions\n* Shipped v2\n\n## Later\n\nMoved to <b>platform</b>.",
			"Owned the billing service. Also on call.\n\nLater\n\nMoved to platform.",
			[]string{"Cut costs by 30% across regions", "Shipped v2"},
		},
		{"ordered and nested", "1. First\n   - sub point\n2. Second", "", []string{"First sub point", "Second"}},
		{"autolink and code block", "See <https://a.example>\n\n```\nmake build\n```", "See https://a.example\n\nmake build", []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			summary, highlights := Split(c.in)
			if summary != c.summary {
				t.Errorf("summary = %q, want %q", summary, c.summary)
			}
			if !reflect.DeepEqual(highlights, c.highlights) {
				t.Errorf("highlights = %q, want %q", highlights, c.highlights)
			}
		})
	}
}
