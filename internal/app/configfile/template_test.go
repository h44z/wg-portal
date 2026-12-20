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
			peer.Interface.PublicKey = "TrMvSoP4jYQlY6RIzBgbssQqY3vxI2Pi+y71lOWWXX0="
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

func TestExportRejectsInvalidPeerKeys(t *testing.T) {
	handler, err := newTemplateHandler()
	require.NoError(t, err)
	valid := domain.Peer{Identifier: "valid"}
	valid.Interface.KeyPair, err = domain.NewFreshKeypair()
	require.NoError(t, err)
	invalid := valid
	invalid.Identifier = "invalid"
	invalid.PresharedKey = domain.PreSharedKey(valid.Interface.PublicKey + "\n")

	r, err := handler.GetInterfaceConfig(&domain.Interface{}, []domain.Peer{invalid, valid})
	require.NoError(t, err)
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "Peer: invalid")
	assert.Contains(t, string(out), "Peer: valid")

	_, err = handler.GetPeerConfig(&invalid, domain.ConfigStyleWgQuick)
	assert.ErrorIs(t, err, domain.ErrInvalidData)
}
