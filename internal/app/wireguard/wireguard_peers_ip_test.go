package wireguard

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/h44z/wg-portal/internal/config"
	"github.com/h44z/wg-portal/internal/domain"
)

// ipTestDB reports the given addresses as used, grouped by subnet like the real repository.
type ipTestDB struct {
	mockDB
	used []domain.Cidr
}

func (f *ipTestDB) GetUsedIpsPerSubnet(_ context.Context, subnets []domain.Cidr) (
	map[domain.Cidr][]domain.Cidr,
	error,
) {
	result := make(map[domain.Cidr][]domain.Cidr)
	for _, ip := range f.used {
		var subnet domain.Cidr
		for _, s := range subnets {
			if s.Contains(ip) {
				subnet = s
				break
			}
		}
		result[subnet] = append(result[subnet], ip)
	}
	return result, nil
}

func TestGetFreshPeerIpConfig_StaysInSubnet(t *testing.T) {
	for _, tc := range []struct {
		name, networks string
		used           []string
		want           string // empty if no address is left
	}{
		{"first free address", "10.0.0.0/29", []string{"10.0.0.1/29", "10.0.0.3/32"}, "10.0.0.2/32"},
		{"last free address", "10.0.0.0/30", []string{"10.0.0.1/30"}, "10.0.0.2/32"},
		{"exhausted", "10.0.0.0/30", []string{"10.0.0.1/30", "10.0.0.2/32"}, ""},
		{"point to point", "10.0.0.0/31", nil, "10.0.0.1/32"},
		{"point to point exhausted", "10.0.0.0/31", []string{"10.0.0.1/32"}, ""},
		{"single address", "10.0.0.5/32", nil, ""},
		{"end of address space", "255.255.255.252/30", []string{"255.255.255.253/32", "255.255.255.254/32"}, ""},
		{"last IPv6 address", "fd00::/126", []string{"fd00::1/126", "fd00::2/128"}, "fd00::3/128"},
		{"IPv6 exhausted", "fd00::/126", []string{"fd00::1/126", "fd00::2/128", "fd00::3/128"}, ""},
		{"second network exhausted", "10.0.0.0/24,fd00::/127", []string{"fd00::1/128"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			used, err := domain.CidrsFromArray(tc.used)
			require.NoError(t, err)
			m := Manager{cfg: &config.Config{}, db: &ipTestDB{used: used}}

			ips, err := m.getFreshPeerIpConfig(context.Background(), &domain.Interface{PeerDefNetworkStr: tc.networks})
			if tc.want == "" {
				assert.ErrorContains(t, err, "is exhausted")
				assert.Empty(t, ips)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, domain.CidrsToString(ips))
		})
	}
}
