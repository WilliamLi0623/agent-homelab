package main

import "testing"

// Every numeric spelling of an all-interface bind is refused, not only the
// canonical ones.
func TestGatewayRejectsAllUnspecifiedAddresses(t *testing.T) {
	for _, address := range []string{
		"[::0]:8090", "[0:0:0:0:0:0:0:0]:8090", "[::ffff:0.0.0.0]:8090", "[0::]:8090", "[::%eth0]:8090",
		"0.0.0.0:8090", "[::]:8090", ":8090", "*:8090",
		"0:8090", "0x0:8090", "00.0.0.0:8090", "0.0:8090", "000000:8090",
	} {
		if err := validatePrivateListenAddress(address); err == nil {
			t.Errorf("accepted all-interface address %q", address)
		}
	}
	for _, address := range []string{"127.0.0.1:8090", "[::1]:8090", "localhost:8090", "192.0.2.10:8090", "gateway.example.invalid:8090"} {
		if err := validatePrivateListenAddress(address); err != nil {
			t.Errorf("refused specific address %q: %v", address, err)
		}
	}
}
