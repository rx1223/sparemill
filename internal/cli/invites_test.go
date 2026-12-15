package cli

import (
	"strings"
	"testing"
)

func TestBatchInviteArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		path string
		ok   bool
	}{
		{[]string{"invite"}, "invite", true}, {[]string{"invite", "--count", "5"}, "invite", true},
		{[]string{"invite", "--recipient", "Zoe", "--recipient", "Kit"}, "invite", true},
		{[]string{"invite", "--count", "0"}, "", false}, {[]string{"invite", "--count", "2", "--recipient", "One"}, "", false},
		{[]string{"invites"}, "invites", true}, {[]string{"invite-reissue", "--id", "abc"}, "invite-reissue", true},
		{[]string{"invite-revoke", "--id", "abc"}, "invite-revoke", true},
	} {
		op, err := parse("coordinator", tc.args, strings.NewReader(""))
		if (err == nil) != tc.ok || tc.ok && op.path != tc.path {
			t.Errorf("parse %v = %q, %v", tc.args, op.path, err)
		}
		if tc.ok {
			if _, err := parse("runner", tc.args, strings.NewReader("")); err == nil {
				t.Errorf("runner accepted %v", tc.args)
			}
		}
	}
}
