package overheard

import "testing"

func TestSplitSentencesCJK(t *testing.T) {
	got := splitSentences("你好。世界！This is fine. Another one?")
	if len(got) != 4 {
		t.Fatalf("got %d sentences: %v", len(got), got)
	}
	if got[0] != "你好。" || got[1] != "世界！" {
		t.Errorf("unexpected CJK split: %v", got)
	}
}

func TestSegmentsFromTextDistributes(t *testing.T) {
	segs := segmentsFromText("Hello there. How are you?", 4000, nil)
	if len(segs) != 2 {
		t.Fatalf("got %d segments: %+v", len(segs), segs)
	}
	if segs[0].StartMs != 0 || segs[1].EndMs != 4000 {
		t.Errorf("unexpected bounds: %+v", segs)
	}
	if segs[0].EndMs <= 0 || segs[0].EndMs >= 4000 {
		t.Errorf("first segment should be proportional: %+v", segs[0])
	}
	if segs[1].StartMs != segs[0].EndMs {
		t.Errorf("segments should be contiguous: %+v", segs)
	}
}

func TestSegmentsFromTextEmpty(t *testing.T) {
	if got := segmentsFromText("   ", 1000, nil); got != nil {
		t.Errorf("empty text should produce no segments: %+v", got)
	}
}

func TestPunctuationTokensCJK(t *testing.T) {
	for _, tok := range []string{"。", "！", "？", "、", "；", "："} {
		if !isPunctuationToken(tok) {
			t.Errorf("%q should be punctuation", tok)
		}
	}
	if isPunctuationToken("你好") {
		t.Error("text should not be punctuation")
	}
}
