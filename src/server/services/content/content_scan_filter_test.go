package content

import "testing"

// Debris from a failed transfer must never be reported as installed content.
// A 229-byte JSON blob once reached a console under a title update's name and
// was shown as an active update; anything below a package header is not a
// package.
func TestMinXboxPackageSizeRejectsDebris(t *testing.T) {
	cases := []struct {
		name string
		size int64
		want bool // true = should be treated as a real package
	}{
		{"marker json mis-delivered as a package", 229, false},
		{"empty file", 0, false},
		{"just under a header", 0x367, false},
		{"header boundary", 0x400, true},
		{"a real title update", 36593664, true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := testCase.size >= minXboxPackageSize; got != testCase.want {
				t.Errorf("size %d accepted=%v, want %v", testCase.size, got, testCase.want)
			}
		})
	}
}
