package main

import "testing"

func TestListenInterface(t *testing.T) {
	for s, port := range map[string]uint16{
		"0.0.0.0:1":       1,
		"0.0.0.0:32767":   32767,
		"0.0.0.0:32768":   32768,
		"127.0.0.1:65535": 65535,
	} {
		if err := validateIPPort([]string{s}); err != nil {
			t.Errorf("%s refused: %v", s, err)
			continue
		}
		if _, got := getIPPort(s); got != port {
			t.Errorf("%s: port %d, want %d", s, got, port)
		}
	}
	for _, s := range []string{"0.0.0.0:65536", "0.0.0.0:-1", "0.0.0.0:", "0.0.0.0", "host:4444"} {
		if err := validateIPPort([]string{s}); err == nil {
			t.Errorf("%s accepted", s)
		}
	}
}
