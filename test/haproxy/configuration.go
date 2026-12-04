package haproxytest

import (
	"os"
	"path/filepath"
	"testing"
)

// Configuration supplies a real parser/transaction input and a controllable
// external validator. Creating failureFile rejects validation, never -v calls.
func Configuration(t *testing.T) (configFile, binary, failureFile string) {
	t.Helper()
	root := t.TempDir()
	configFile, binary, failureFile = filepath.Join(root, "haproxy.cfg"), filepath.Join(root, "haproxy"), filepath.Join(root, "reject")
	config := "# _version=1\nglobal\n\ndefaults haproxytech\n mode http\n timeout connect 1s\n timeout client 1s\n timeout server 1s\n"
	if err := os.WriteFile(configFile, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$*\" in *-v*) printf 'HAProxy version 3.4.7 2026/10/14\\n'; exit 0;; esac\n" +
		"if test -e '" + failureFile + "'; then printf '[ALERT] forced validation failure\\n' >&2; exit 1; fi\nexit 0\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return configFile, binary, failureFile
}
