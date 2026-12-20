package configfile

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/h44z/wg-portal/internal/domain"
)

func TestGetInterfaceConfig_ServerPeerAllowedIPs(t *testing.T) {
	cidr := func(s string) []domain.Cidr {
		c, err := domain.CidrsFromString(s)
		require.NoError(t, err)
		return c
	}

	tests := []struct {
		name      string
		addresses []domain.Cidr
		extra     string
		want      string // expected AllowedIPs line, empty means the line must be omitted
	}{
		{"addresses only", cidr("10.0.0.2/32"), "", "AllowedIPs = 10.0.0.2/32"},
		{"addresses and extra", cidr("10.0.0.2/32"), "192.168.1.0/24", "AllowedIPs = 10.0.0.2/32, 192.168.1.0/24"},
		{"extra only", nil, "192.168.1.0/24", "AllowedIPs = 192.168.1.0/24"},
		{"nothing assigned", nil, "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, err := newTemplateHandler()
			require.NoError(t, err)

			peer := domain.Peer{Identifier: "peer1", ExtraAllowedIPsStr: tt.extra}
			peer.Interface.Addresses = tt.addresses

			r, err := handler.GetInterfaceConfig(&domain.Interface{
				Identifier: "wg0",
				Type:       domain.InterfaceTypeServer,
			}, []domain.Peer{peer})
			require.NoError(t, err)
			out, err := io.ReadAll(r)
			require.NoError(t, err)

			if tt.want == "" {
				assert.NotContains(t, string(out), "AllowedIPs")
				return
			}
			assert.Contains(t, strings.Split(string(out), "\n"), tt.want)
		})
	}
}
