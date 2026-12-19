package telegramarchive

import "testing"

func TestParseTitleAndKind(t *testing.T) {
	tests := []struct {
		input string
		title string
		kind  string
	}{
		{
			input: "فیلم: Inception 2010",
			title: "Inception",
			kind:  "movie",
		},
		{
			input: "سریال: Breaking Bad قسمت 2 2008",
			title: "Breaking Bad",
			kind:  "series",
		},
		{
			input: "Dark episode 3 2019",
			title: "Dark",
			kind:  "series",
		},
	}

	for _, test := range tests {
		title, kind := ParseTitleAndKind(test.input)

		if title != test.title {
			t.Errorf("expected title %q, got %q", test.title, title)
		}

		if kind != test.kind {
			t.Errorf("expected kind %q, got %q", test.kind, kind)
		}
	}
}