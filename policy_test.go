package main

import (
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
)

func TestExpandDefaults(t *testing.T) {
	cases := []struct {
		name string
		user []string
		want string
	}{
		{"unset keeps the built-ins", nil, "d1 d2"},
		{"empty keeps the built-ins", []string{}, "d1 d2"},
		{"no token replaces", []string{"u1"}, "u1"},
		{"token splices in place", []string{"u1", "$defaults", "u2"}, "u1 d1 d2 u2"},
		{"later tokens are dropped", []string{"$defaults", "u1", "$defaults"}, "d1 d2 u1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.ReplaceAll(expandDefaults(tc.user, []string{"d1", "d2"}), "\n\n", " "); got != tc.want {
				t.Fatalf("expandDefaults(%v) = %q, want %q", tc.user, got, tc.want)
			}
		})
	}
}

func TestAssemblePolicyFillsEverySlot(t *testing.T) {
	system := assemblePolicy(json.RawMessage(`{"auto_mode":{"environment":["env-user {{SOFT_BLOCK}}"],"allow":["allow-user"],"hard_deny":["hard-user"]}}`))
	rest := system
	// In order, with the unset list on its built-ins and the user's own text never treated as a slot.
	for _, want := range []string{"env-user {{SOFT_BLOCK}}", "## HARD BLOCK", "hard-user", "## SOFT BLOCK", defaultSoftDeny[0], "## ALLOW", "allow-user", replyFormatPrompt} {
		_, after, ok := strings.Cut(rest, want)
		if !ok {
			t.Fatalf("policy lacks %q after the preceding section: %q", want, system)
		}
		rest = after
	}
	if strings.Contains(assemblePolicy(nil), "{{") {
		t.Fatalf("default policy keeps an unfilled slot")
	}
}

func TestReplyFormatNamesEveryCategory(t *testing.T) {
	for _, category := range categories {
		if !strings.Contains(replyFormatPrompt, category) {
			t.Fatalf("reply format lacks category %q", category)
		}
	}
}
