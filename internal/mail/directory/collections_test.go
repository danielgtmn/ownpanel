package directory

import "testing"

func TestMayShareCollection(t *testing.T) {
	d := sharingDir()
	for _, c := range []struct {
		owner, receiver byte
		want            bool
	}{
		{'a', 'b', true},  // same organisation, other domain
		{'b', 'a', true},  // both ways
		{'a', 'a', false}, // not with itself
		{'a', 'c', false}, // another organisation
		{'a', 'd', false}, // a shared mailbox cannot sign in
		{'d', 'a', false}, // nor share its own (grants do that)
		{'a', 'z', false}, // unknown
	} {
		if got := d.MayShareCollection(sid(c.owner), sid(c.receiver)); got != c.want {
			t.Errorf("%c to %c: %v, want %v", c.owner, c.receiver, got, c.want)
		}
	}
}
