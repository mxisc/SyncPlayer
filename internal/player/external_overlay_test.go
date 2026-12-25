package player

import (
	"strings"
	"testing"
)

func TestBuildExternalSubtitleASSPositionsAndEscaping(t *testing.T) {
	positions := []string{
		"top-left", "top-center", "top-right",
		"middle-left", "center", "middle-right",
		"bottom-left", "bottom-center", "bottom-right",
	}
	for _, pos := range positions {
		ev, err := buildExternalSubtitleASS("", "Aroma Hit - Get Ready\n3", pos)
		if err != nil {
			t.Fatalf("position %s failed: %v", pos, err)
		}
		if strings.Contains(ev, "\n") {
			t.Fatalf("event for %s must be single-line for ass-events, got %q", pos, ev)
		}
		if !strings.Contains(ev, `Aroma Hit - Get Ready\N3`) {
			t.Fatalf("expected ASS line break for %s, got %q", pos, ev)
		}
	}

	bilingual, err := buildExternalSubtitleASS("Hold {it}", "屏住\\N呼吸", "center")
	if err != nil {
		t.Fatalf("bilingual failed: %v", err)
	}
	if !strings.Contains(bilingual, `\an5\pos(640,360)`) || !strings.Contains(bilingual, "Hold ｛it｝") {
		t.Fatalf("unexpected bilingual ASS event: %q", bilingual)
	}

	empty, err := buildExternalSubtitleASS("  ", "", "center")
	if err != nil || empty != "" {
		t.Fatalf("expected empty event without error, got %q, %v", empty, err)
	}

	if _, err := buildExternalSubtitleASS("", "hi", "invalid-pos"); err == nil {
		t.Fatal("expected error for invalid position")
	}
}
