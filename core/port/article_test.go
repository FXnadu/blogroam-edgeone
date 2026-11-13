package port

import "testing"

func TestCursorRoundTrip(t *testing.T) {
	cases := []struct {
		at int64
		id string
	}{
		{1770000000, "01JDYG7W3NPMQ8Z1A2B3C4D5E6"},
		{0, "x"},
		{-1, "id-with-dash"}, // 负数时间戳仅测编解码健壮性
	}
	for _, c := range cases {
		cursor := EncodeCursor(c.at, c.id)
		at, id, ok := DecodeCursor(cursor)
		if !ok || at != c.at || id != c.id {
			t.Fatalf("round trip failed: got (%d, %q, %v) for (%d, %q)", at, id, ok, c.at, c.id)
		}
	}
}

func TestDecodeCursorInvalid(t *testing.T) {
	for _, s := range []string{"", "!!!", "not-base64", "aW52YWxpZA", "MTIz"} {
		if _, _, ok := DecodeCursor(s); ok {
			t.Fatalf("cursor %q decoded successfully, want rejection", s)
		}
	}
}
