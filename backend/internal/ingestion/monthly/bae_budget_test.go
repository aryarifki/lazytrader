package monthly

import "testing"

func TestIsThrottleErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"http429", errStr("429 on primary/ListedCompany/GetAnnouncement"), true},
		{"cfChallenge", errStr("cloudflare challenge"), true},
		{"cfChallengeDownload", errStr("cloudflare challenge on download"), true},
		{"http404", errStr("HTTP 404 on x"), false},
		{"decodeErr", errStr("decode GetAnnouncement: invalid character"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isThrottleErr(tc.err); got != tc.want {
				t.Fatalf("isThrottleErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

type errStr string

func (e errStr) Error() string { return string(e) }
