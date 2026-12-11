package main

import "testing"

func TestMajorToMinor(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		bad  bool
	}{
		{"123.45", 1234500, false},
		{"0.01", 100, false},
		{"1", 10000, false},
		{"1.2345", 12345, false},
		{"1.23456", 12346, false}, // round half away from zero on the dropped digit
		{"1.23454", 12345, false},
		{" 7.5 ", 75000, false},
		{"", 0, true},
		{"abc", 0, true},
		{"1,50", 0, true},
		{"99999999999999999999", 0, true},
	}
	for _, c := range cases {
		got, err := majorToMinor(c.in, 4)
		if c.bad {
			if err == nil {
				t.Errorf("majorToMinor(%q) = %d, want error", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("majorToMinor(%q) = %d, %v, want %d", c.in, got, err, c.want)
		}
	}
}
