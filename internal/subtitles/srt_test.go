package subtitles

import "testing"

func TestParseSRTStandardAndEdgeCases(t *testing.T) {
	raw := "\xef\xbb\xbf1\r\n00:15:45,266 --> 00:15:49,250\r\n{\\an8}WARMUP HIT\r\n\r\n" +
		"2\r\n00:17:03.183 --> 00:17:04.183 X1:100\r\nAroma Hit - Get Ready\r\n3\r\n\r\n" +
		"3\r\n00:01:02,5 --> 00:01:05,00\r\nFirst line\r\n\r\n" +
		"4\r\n00:02:00,000 --> 00:01:59,000\r\nInvalid order\r\n"
	cues, err := ParseSRT([]byte(raw))
	if err != nil {
		t.Fatalf("ParseSRT failed: %v", err)
	}
	if len(cues) != 3 {
		t.Fatalf("expected 3 cues, got %d: %+v", len(cues), cues)
	}
	if cues[0].StartMS != 62500 || cues[0].EndMS != 65000 || cues[0].Original != "First line" {
		t.Fatalf("unexpected first sorted cue: %+v", cues[0])
	}
	if cues[1].Original != "WARMUP HIT" || cues[1].StartMS != 945266 || cues[1].EndMS != 949250 {
		t.Fatalf("unexpected second cue: %+v", cues[1])
	}
	if cues[2].Original != "Aroma Hit - Get Ready\n3" || cues[2].StartMS != 1023183 || cues[2].EndMS != 1024183 {
		t.Fatalf("unexpected third cue: %+v", cues[2])
	}
}

func TestParseSRTWhitespaceSeparatorsAndMissingBlankLines(t *testing.T) {
	raw := "1\n00:00:01,000 --> 00:00:02,000\nLine A\n   \n2\n00:00:03,000 --> 00:00:04,000\nLine B\n3\n00:00:05,000 --> 00:00:06,000\nLine C\n"
	cues, err := ParseSRT([]byte(raw))
	if err != nil {
		t.Fatalf("ParseSRT failed: %v", err)
	}
	if len(cues) != 3 || cues[0].Original != "Line A" || cues[1].Original != "Line B" || cues[2].Original != "Line C" {
		t.Fatalf("unexpected cues: %+v", cues)
	}
}

func TestParseSRTEmptyOrInvalid(t *testing.T) {
	if _, err := ParseSRT([]byte("not an srt file\njust text")); err == nil {
		t.Fatal("expected error for invalid srt")
	}
	if _, err := ParseSRT([]byte("1\n00:00:01,000 --> 00:00:02,000\n   \n")); err == nil {
		t.Fatal("expected error for empty cue text")
	}
}

func TestExternalPathForMedia(t *testing.T) {
	if got := ExternalPathForMedia(`F:\video\test.mp4`); got != `F:\video\test.srt` {
		t.Fatalf("unexpected path: %q", got)
	}
	if got := ExternalPathForMedia(""); got != "" {
		t.Fatalf("expected empty path, got %q", got)
	}
	if got := TranslatedSRTPathForMedia(`F:\video\test.mp4`); got != `F:\video\test.zh.srt` {
		t.Fatalf("unexpected translated path: %q", got)
	}
	if got := TranslatedSRTPathForMedia(""); got != "" {
		t.Fatalf("expected empty translated path, got %q", got)
	}
}

func TestFormatAndWriteSRT(t *testing.T) {
	cues := []Cue{
		{StartMS: 5000, EndMS: 7500, Original: "Hello", Translation: "你好"},
		{StartMS: 1000, EndMS: 3000, Original: "测试", Translation: "测试"},
		{StartMS: 3500, EndMS: 3500, Original: "Skip", Translation: "跳过"},
	}
	zhOnly := FormatSRT(cues, false)
	if zhOnly != "1\n00:00:01,000 --> 00:00:03,000\n测试\n\n2\n00:00:05,000 --> 00:00:07,500\n你好\n\n" {
		t.Fatalf("unexpected zhOnly srt:\n%s", zhOnly)
	}
	bilingual := FormatSRT(cues, true)
	if bilingual != "1\n00:00:01,000 --> 00:00:03,000\n测试\n\n2\n00:00:05,000 --> 00:00:07,500\nHello\n你好\n\n" {
		t.Fatalf("unexpected bilingual srt:\n%s", bilingual)
	}
	outPath := t.TempDir() + `/out.zh.srt`
	if err := WriteSRT(outPath, cues, true); err != nil {
		t.Fatalf("WriteSRT failed: %v", err)
	}
	parsed, err := ParseSRT([]byte(bilingual))
	if err != nil || len(parsed) != 2 || parsed[1].Original != "Hello\n你好" {
		t.Fatalf("round-trip failed: len=%d err=%v", len(parsed), err)
	}
}
