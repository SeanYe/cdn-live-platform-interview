package config

import "testing"

func TestValidateLoopbackAddress(t *testing.T) {
	valid := []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080"}
	for _, address := range valid {
		if err := validateLoopbackAddress(address); err != nil {
			t.Errorf("validateLoopbackAddress(%q): %v", address, err)
		}
	}
	invalid := []string{"0.0.0.0:8080", ":8080", "192.0.2.1:8080", "not-an-address"}
	for _, address := range invalid {
		if err := validateLoopbackAddress(address); err == nil {
			t.Errorf("validateLoopbackAddress(%q) unexpectedly succeeded", address)
		}
	}
}
