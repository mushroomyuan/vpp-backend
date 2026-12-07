package authz

import "testing"

func TestIsReadAction(t *testing.T) {
	tests := []struct {
		action string
		want   bool
	}{
		{ActionRead, true},
		{"write", false},
		{"delete", false},
		{"submit", false},
		{"ack", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := IsReadAction(tc.action); got != tc.want {
			t.Fatalf("IsReadAction(%q)=%v want %v", tc.action, got, tc.want)
		}
	}
}
