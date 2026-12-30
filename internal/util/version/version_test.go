package version

import "testing"

func TestCompareRejectsUnexpectedFormats(t *testing.T) {
	for _, bad := range []string{"latest", "v2.9", "-1.0.0", "+1.0.0", "3.4.1-custom", "2147483648.0.0", ""} {
		if _, ok := Compare(bad, "2.9.3"); ok {
			t.Fatalf("Compare(%q, 2.9.3) succeeded, want rejected", bad)
		}
	}
}

func TestClassifyPanelVersionAndExplicitChannelSupport(t *testing.T) {
	cases := []struct {
		raw          string
		wantChannel  PanelChannel
		wantNorm     string
		wantExplicit bool
	}{
		{"v3.12.0", ChannelStable, "3.12.0", true},
		{" 3.4.1 ", ChannelStable, "3.4.1", true},
		{"3.4.0", ChannelStable, "3.4.0", false},
		{"3.3.1", ChannelStable, "3.3.1", false},
		{"v2.9.9", ChannelStable, "2.9.9", false},
		{"dev+1a2b3c4d", ChannelDev, "1a2b3c4d", true},
		{"dev+1A2B3C4D5E6F7A8B9C0D1E2F3A4B5C6D7E8F9A0B", ChannelDev, "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b", true},
		{"", ChannelUnknown, "", false},
		{"?", ChannelUnknown, "", false},
		{"dev", ChannelUnknown, "", false},
		{"dev+", ChannelUnknown, "", false},
		{"dev+ 1a2b3c4d", ChannelUnknown, "", false},
		{"dev+123456", ChannelUnknown, "", false},
		{"dev+1a2b3c4g", ChannelUnknown, "", false},
		{"dev+1a2b3c4d-dirty", ChannelUnknown, "", false},
		{"nightly-1", ChannelUnknown, "", false},
		{"3.4.1-fork", ChannelUnknown, "", false},
		{"2147483648.0.0", ChannelUnknown, "", false},
		{"remnawave-1.0.0", ChannelUnknown, "", false},
	}
	for _, tc := range cases {
		ch, norm := ClassifyPanelVersion(tc.raw)
		if ch != tc.wantChannel || norm != tc.wantNorm {
			t.Fatalf("ClassifyPanelVersion(%q) = (%q, %q), want (%q, %q)", tc.raw, ch, norm, tc.wantChannel, tc.wantNorm)
		}
		if got := SupportsExplicitUpdateChannel(tc.raw); got != tc.wantExplicit {
			t.Fatalf("SupportsExplicitUpdateChannel(%q) = %v, want %v", tc.raw, got, tc.wantExplicit)
		}
	}
}

func TestCommitsEqual(t *testing.T) {
	full := "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b"
	if !CommitsEqual("1a2b3c4d", full) || !CommitsEqual(full, "1A2B3C4D") {
		t.Fatal("short/full commit prefix should match case-insensitively")
	}
	if CommitsEqual("deadbeef", full) || CommitsEqual("", full) || CommitsEqual("nothex!!", full) {
		t.Fatal("mismatched or invalid commit should not match")
	}
}

// Fork releases are an upstream version plus a Mahsa revision (v3.9.0-mahsa-r1): the
// revision orders builds of one upstream version, and a plain upstream tag is revision 0.
func TestCompareMahsaRevisions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"v3.9.0-mahsa-r2", "3.9.0-mahsa-r1", 1},
		{"3.9.0-mahsa-r1", "v3.9.0-mahsa-r1", 0},
		{"3.9.0-mahsa-r1", "v3.9.0", 1},
		{"3.9.0-mahsa-r10", "3.9.0-mahsa-r9", 1},
		{"3.10.0", "3.9.0-mahsa-r5", 1},
		{"3.9.0-mahsa-r1", "v3.5.0", 1},
		{"v2.8.4-mahsa-r2", "3.9.0", -1},
	}
	for _, tc := range tests {
		t.Run(tc.a+" vs "+tc.b, func(t *testing.T) {
			got, ok := Compare(tc.a, tc.b)
			if !ok || got != tc.want {
				t.Fatalf("Compare(%q, %q) = %d, %v; want %d, true", tc.a, tc.b, got, ok, tc.want)
			}
		})
	}
}

func TestCompareRejectsOtherSuffixes(t *testing.T) {
	for _, v := range []string{"3.9.0-beta", "3.9.0-mahsa-r", "3.9.0-mahsa-rX", "3.9.0-mahsa-r1-extra", "3.9.0+mahsa"} {
		if _, ok := Compare(v, "3.9.0"); ok {
			t.Errorf("Compare(%q, ...) parsed an unknown version format", v)
		}
	}
}
