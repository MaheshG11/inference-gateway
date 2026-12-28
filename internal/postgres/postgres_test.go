package postgres

import (
	"strings"
	"testing"
)

func TestConnectFails(t *testing.T) {
	for name, url := range map[string]string{
		"empty":     "",
		"not a URL": "postgres://u:s3cret@host:notaport/db",
		"no server": "postgres://u:s3cret@127.0.0.1:1/db",
	} {
		pool, err := Connect(t.Context(), url)
		if err == nil {
			pool.Close()
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: password in the error: %v", name, err)
		}
	}
}
