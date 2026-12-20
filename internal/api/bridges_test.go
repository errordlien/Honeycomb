package api

import "testing"

func TestProvisionAllowed(t *testing.T) {
	ok := [][2]string{
		{"GET", "v3/whoami"},
		{"GET", "v3/login/flows"},
		{"POST", "v3/login/start/qr"},
		{"POST", "v3/login/step/abc123/fi.mau.whatsapp.qr/display_and_wait"},
		{"POST", "v3/login/step/abc/phone/user_input"},
		{"POST", "v3/logout/61400000000"},
	}
	for _, c := range ok {
		if !provisionAllowed(c[0], c[1]) {
			t.Errorf("%s %s refused", c[0], c[1])
		}
	}
	bad := [][2]string{
		{"POST", "v3/whoami"},
		{"GET", "v3/login/start/qr"},
		{"POST", "v3/logout/.."},
		{"POST", "v3/logout/a/../../x"},
		{"POST", "v3/login/step/a/b/webauthn"},
		{"GET", "v1/bridge/foo"},
		{"GET", "../../_synapse/admin"},
	}
	for _, c := range bad {
		if provisionAllowed(c[0], c[1]) {
			t.Errorf("%s %s allowed", c[0], c[1])
		}
	}
}
