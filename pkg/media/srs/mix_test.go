package srs

import "testing"

func TestBuildAndParseMixStreamName(t *testing.T) {
	if got := BuildMixStreamName("room_abc123"); got != "room_abc123_mix" {
		t.Fatalf("BuildMixStreamName = %q, want room_abc123_mix", got)
	}
	if got := BuildMixStreamName("room_abc123_mix"); got != "room_abc123_mix" {
		t.Fatalf("BuildMixStreamName idempotent = %q", got)
	}
	if got := BuildMixStreamName("   "); got != "" {
		t.Fatalf("BuildMixStreamName blank = %q", got)
	}

	base, ok := ParseMixStreamName("room_abc123_mix")
	if !ok || base != "room_abc123" {
		t.Fatalf("ParseMixStreamName valid = (%q, %v)", base, ok)
	}
	for _, invalid := range []string{"", "_mix", "room_abc123", "room_abc123_720p"} {
		if b, matched := ParseMixStreamName(invalid); matched {
			t.Fatalf("ParseMixStreamName(%q) unexpectedly matched base=%q", invalid, b)
		}
	}
}
