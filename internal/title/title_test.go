package title

import "testing"

func TestLookup(t *testing.T) {
	tests := []struct {
		id   uint32
		want Entry
		ok   bool
	}{
		{1004, Entry{FF3, "us"}, true},
		{1001, Entry{FF3, "jp"}, true},
		{1007, Entry{FF3, "eu"}, true},
		{1015, Entry{RoF, "us"}, true},
		{1016, Entry{RoF, "eu"}, true},
		{1006, Entry{RoF, "jp"}, true},
		{0, Entry{}, false},
		{1005, Entry{}, false},
	}
	for _, tt := range tests {
		got, ok := Lookup(tt.id)
		if got != tt.want || ok != tt.ok {
			t.Errorf("Lookup(%d) = %+v, %v; want %+v, %v", tt.id, got, ok, tt.want, tt.ok)
		}
	}
}
