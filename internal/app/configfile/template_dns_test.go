package configfile

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/h44z/wg-portal/internal/domain"
)

func TestGetInterfaceConfig_ClientDNS(t *testing.T) {
	tests := []struct {
		name   string
		search string
		want   string
	}{
		{"servers only", "", "DNS = 10.0.0.53"},
		{"servers and search domains", "wg.local,example.com", "DNS = 10.0.0.53, wg.local,example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, err := newTemplateHandler()
			require.NoError(t, err)

			r, err := handler.GetInterfaceConfig(&domain.Interface{
				Identifier:   "wg0",
				Type:         domain.InterfaceTypeClient,
				DnsStr:       "10.0.0.53",
				DnsSearchStr: tt.search,
			}, nil)
			require.NoError(t, err)
			out, err := io.ReadAll(r)
			require.NoError(t, err)

			assert.Contains(t, strings.Split(string(out), "\n"), tt.want)
		})
	}
}
