package compact

import (
	"testing"

	"github.com/k1lgor/g0lite/internal/llm"
)

func TestTokensParsing(t *testing.T) {
	cases := map[string]int{"150k": 150000, "200000": 200000, "1.5k": 1500, "0": 0}
	for in, want := range cases {
		got, err := Tokens(in)
		if err != nil || got != want {
			t.Errorf("Tokens(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := Tokens("abc"); err == nil {
		t.Errorf("Tokens(abc) should fail")
	}
}

func TestEstimateIgnoresImageData(t *testing.T) {
	short := []llm.Message{{"role": "user", "content": "hello"}}
	img := []llm.Message{{"role": "user", "content": []map[string]any{{
		"type": "image_url",
		"image_url": map[string]any{
			"url": "data:image/png;base64," + string(make([]byte, 4000)),
		},
	}}}}
	a, b := Estimate(short), Estimate(img)
	if a <= 0 {
		t.Fatalf("short estimate = %d", a)
	}
	if b > 20 {
		t.Fatalf("image bytes counted in estimate: %d", b)
	}
}

func TestBreakdownAndReportHaveLines(t *testing.T) {
	lines := Report()
	if len(lines) < 4 || lines[0] == "" || lines[2] != "Estimated context window breakdown:" {
		t.Fatalf("Report = %#v", lines)
	}
}
