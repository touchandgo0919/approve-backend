package approval

import "testing"

func TestTransitionORANDReject(t *testing.T) {
	cases := []struct {
		kind, action  string
		pending       int
		advance, skip bool
		terminal      string
	}{
		{"OR", "APPROVED", 2, true, true, ""},
		{"AND", "APPROVED", 1, false, false, ""},
		{"AND", "APPROVED", 0, true, false, ""},
		{"OR", "REJECTED", 2, false, true, "REJECTED"},
		{"AND", "REJECTED", 1, false, true, "REJECTED"},
	}
	for _, c := range cases {
		advance, skip, terminal, err := transition(c.kind, c.action, c.pending)
		if err != nil || advance != c.advance || skip != c.skip || terminal != c.terminal {
			t.Errorf("%+v => %v %v %s %v", c, advance, skip, terminal, err)
		}
	}
}
