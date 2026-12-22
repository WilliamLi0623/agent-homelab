package main

import (
	"strings"
	"testing"
)

func TestValidatePrivateAddressRejectsWildcardSpellings(t *testing.T) {
	for _, address := range []string{
		"", ":8081", "[]:8081", " :8081", "*:8081",
		"0.0.0.0:8081", "0.0.0.0 :8081", "[0.0.0.0]:8081",
		"[::]:8081", "[::0]:8081", "[0:0:0:0:0:0:0:0]:8081", "[0000:0000::]:8081",
		"[::%eth0]:8081", "[::0.0.0.0]:8081",
		"[::ffff:0.0.0.0]:8081", "[::ffff:0:0]:8081", "[::FFFF:0.0.0.0%eth0]:8081",
		"0:8081", "00:8081", "0.0:8081", "0x0:8081", "0X0:8081", "00.0.0.0:8081", "0.0.0.0.:8081",
	} {
		_, err := loadUIConfig(accessEnv(nil), address, "", "", "")
		if address == "" {
			// An empty flag selects the loopback default; check the validator.
			err = validatePrivateAddress(address)
		}
		if err == nil {
			t.Errorf("accepted all-interface address %q", address)
		} else if !strings.Contains(err.Error(), "UI BFF") {
			t.Errorf("address %q refused for another reason: %v", address, err)
		}
	}
	for _, address := range []string{
		"127.0.0.1:8081", "[::1]:8081", "[::ffff:127.0.0.1]:8081", "localhost:8081",
		"192.0.2.10:8081", "[2001:db8::10]:8081", "[fe80::1%eth0]:8081", "console.example.invalid:8081",
	} {
		config, err := loadUIConfig(accessEnv(nil), address, "", "", "")
		if err != nil {
			t.Errorf("refused specific address %q: %v", address, err)
		} else if config.ListenAddress != address {
			t.Errorf("listen address %q became %q", address, config.ListenAddress)
		}
	}
}

func TestLoadUIConfigRefusesAllowlistWithoutAddresses(t *testing.T) {
	for _, emails := range []string{",", ",,,", " , ,\t"} {
		for _, serviceTokens := range []string{"", "1"} {
			_, err := loadUIConfig(accessEnv(map[string]string{
				"TASK_UI_ACCESS_ALLOWED_EMAILS":       emails,
				"TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS": serviceTokens,
			}), "", "", "", "")
			if err == nil || !strings.Contains(err.Error(), "TASK_UI_ACCESS_ALLOWED_EMAILS") {
				t.Errorf("allowlist %q with service tokens %q: error = %v, want a refusal naming the variable", emails, serviceTokens, err)
			}
		}
	}
	// Blank entries next to a real address stay harmless; unset stays off.
	config, err := loadUIConfig(accessEnv(map[string]string{"TASK_UI_ACCESS_ALLOWED_EMAILS": "," + testOperatorEmail + ", "}), "", "", "", "")
	if err != nil || len(config.Access.AllowedEmails) != 1 || config.Access.AllowedEmails[0] != testOperatorEmail {
		t.Fatalf("allowlist with a trailing separator: %+v, %v", config.Access, err)
	}
	if _, err := loadUIConfig(accessEnv(nil), "", "", "", ""); err != nil {
		t.Fatalf("unset allowlist refused: %v", err)
	}
}
