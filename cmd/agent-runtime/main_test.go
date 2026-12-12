package main

import "testing"

func TestIsLoopbackListen(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:7419", true},
		{"127.0.0.1:0", true},
		{"localhost:7419", true},
		{"[::1]:7419", true},
		{"0.0.0.0:7419", false},
		{"[::]:7419", false},
		{":7419", false},
		{"192.168.1.10:7419", false},
		{"example.com:7419", false},
		{"not-an-address", false},
	}
	for _, tc := range cases {
		if got := isLoopbackListen(tc.addr); got != tc.want {
			t.Errorf("isLoopbackListen(%q) = %t, want %t", tc.addr, got, tc.want)
		}
	}
}
