package incubator

import (
	"strings"
	"testing"
)

// owner is the examplecorp-period historical address (decision 2026-09-02,
// issue #252): the incubator mailbox IS this address, so messages are filed by
// whether the owner appears in From (Sent), To/CC/Delivered-To (INBOX) or
// nowhere (INBOX/Unmatched).
const owner = "alice.example@vendor.example"

// eml builds a raw message from header lines (no Message-Id needed — layout
// reads headers only, like Key()).
func eml(hdrs ...string) []byte {
	return []byte(strings.Join(hdrs, "\n") + "\n\nbody\n")
}

func TestLayoutOfRoutesByOwner(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{
			name: "from bare owner → Sent",
			raw:  eml("From: alice.example@vendor.example", "To: alle@vendor.example"),
			want: LayoutSent,
		},
		{
			name: "from display+address owner → Sent",
			raw:  eml("From: Alice Example <alice.example@vendor.example>", "To: alle@vendor.example"),
			want: LayoutSent,
		},
		{
			name: "from uppercase owner → Sent (case-insensitive)",
			raw:  eml("From: ALICE.EXAMPLE@VENDOR.EXAMPLE"),
			want: LayoutSent,
		},
		{
			name: "from owner + foreign To → Sent wins over To",
			raw:  eml("From: alice.example@vendor.example", "To: someone@else.com"),
			want: LayoutSent,
		},
		{
			name: "To owner → INBOX",
			raw:  eml("From: boss@example.com", "To: alice.example@vendor.example"),
			want: LayoutInbox,
		},
		{
			name: "Cc owner → INBOX",
			raw:  eml("From: boss@example.com", "To: team@vendor.example", "Cc: alice.example@vendor.example"),
			want: LayoutInbox,
		},
		{
			name: "Delivered-To owner only → INBOX",
			raw:  eml("From: chiliproject@trac.vendor.example", "To: dev@vendor.example", "Delivered-To: alice.example@vendor.example"),
			want: LayoutInbox,
		},
		{
			name: "repeated Delivered-To lines + owner From → Sent (From precedence)",
			raw:  eml("From: Alice Example <alice.example@vendor.example>", "To: dev@vendor.example", "Delivered-To: entwicklung@mail-imap.vendor.lan", "Delivered-To: alice.example@vendor.example"),
			want: LayoutSent,
		},
		{
			name: "repeated Delivered-To only (foreign From) → INBOX",
			raw:  eml("From: list@vendor.example", "To: dev@vendor.example", "Delivered-To: entwicklung@mail-imap.vendor.lan", "Delivered-To: alice.example@vendor.example"),
			want: LayoutInbox,
		},
		{
			name: "owner nowhere → INBOX/Unmatched",
			raw:  eml("From: chiliproject@trac.vendor.example", "To: alle@vendor.example"),
			want: LayoutUnmatched,
		},
		{
			name: "owner only in display name of foreign address → not matched",
			raw:  eml("From: \"alice.example@vendor.example\" <boss@example.com>", "To: x@y.de"),
			want: LayoutUnmatched,
		},
		{
			name: "Bcc owner is not a routing signal → Unmatched",
			raw:  eml("From: boss@example.com", "To: team@vendor.example", "Bcc: alice.example@vendor.example"),
			want: LayoutUnmatched,
		},
		{
			name: "unparseable header with owner substring → substring fallback",
			raw:  eml("From: <@relay1.example.com:alice.example@vendor.example>", "To: x@y.de"),
			want: LayoutSent,
		},
		{
			name: "empty headers → Unmatched",
			raw:  eml("Subject: x"),
			want: LayoutUnmatched,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LayoutOf(tc.raw, owner)
			if err != nil {
				t.Fatalf("LayoutOf: %v", err)
			}
			if got != tc.want {
				t.Fatalf("LayoutOf = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLayoutOfRequiresOwner(t *testing.T) {
	if _, err := LayoutOf(eml("From: alice.example@vendor.example"), ""); err == nil {
		t.Fatal("LayoutOf with empty owner must fail")
	}
}

// TestFromMatches proves the sender filter matching (gator #101): a message
// is filtered when its From header contains one of the configured addresses.
// Rules mirror headerHasOwner: addr-spec compare, case-insensitive, display
// names never match, substring fallback for unparseable legacy values.
func TestFromMatches(t *testing.T) {
	example := []string{"gewinnspiel@example.org"}
	tests := []struct {
		name  string
		raw   []byte
		addrs []string
		want  bool
	}{
		{
			name:  "bare sender address matches",
			raw:   eml("From: gewinnspiel@example.org", "To: prizes@example.com"),
			addrs: example,
			want:  true,
		},
		{
			name:  "quoted display + address matches",
			raw:   eml("From: \"gewinnspiel@example.org\" <gewinnspiel@example.org>", "To: prizes@example.com"),
			addrs: example,
			want:  true,
		},
		{
			name:  "uppercase sender matches (case-insensitive)",
			raw:   eml("From: GEWINNSPIEL@EXAMPLE.ORG", "To: prizes@example.com"),
			addrs: example,
			want:  true,
		},
		{
			name:  "sender only in display name → no match",
			raw:   eml("From: \"gewinnspiel@example.org\" <boss@example.com>", "To: prizes@example.com"),
			addrs: example,
			want:  false,
		},
		{
			name:  "other sender → no match",
			raw:   eml("From: boss@example.com", "To: prizes@example.com"),
			addrs: example,
			want:  false,
		},
		{
			name:  "unparseable From with sender substring → substring fallback",
			raw:   eml("From: <@relay1.example.com:gewinnspiel@example.org>", "To: prizes@example.com"),
			addrs: example,
			want:  true,
		},
		{
			name:  "empty addrs entries are ignored",
			raw:   eml("From: boss@example.com", "To: prizes@example.com"),
			addrs: []string{"", "boss@example.com"},
			want:  true,
		},
		{
			name:  "empty addrs list → no match",
			raw:   eml("From: gewinnspiel@example.org", "To: prizes@example.com"),
			addrs: nil,
			want:  false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FromMatches(tc.raw, tc.addrs)
			if err != nil {
				t.Fatalf("FromMatches: %v", err)
			}
			if got != tc.want {
				t.Fatalf("FromMatches = %v, want %v", got, tc.want)
			}
		})
	}
}
