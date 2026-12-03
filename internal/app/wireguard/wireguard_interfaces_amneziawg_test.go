package wireguard

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/h44z/wg-portal/internal/app/api/v1/backend"
	"github.com/h44z/wg-portal/internal/config"
	"github.com/h44z/wg-portal/internal/domain"
)

type amneziaWGExtrasController struct {
	mockController
	physical domain.PhysicalInterface
}

func (c *amneziaWGExtrasController) SaveInterface(_ context.Context, _ domain.InterfaceIdentifier,
	update func(*domain.PhysicalInterface) (*domain.PhysicalInterface, error),
) error {
	_, err := update(&c.physical)
	return err
}

func TestSaveInterfacePersistsAmneziaWGExtras(t *testing.T) {
	live := domain.AmneziaWGOptions{"H1": "100-200", "Jc": "4"}
	stored := domain.AmneziaWGOptions{"H1": "99", "Jc": "1"}
	patch := domain.AmneziaWGOptions{"Jc": "6"}
	for _, tc := range []struct {
		name                 string
		kernel, update, want domain.AmneziaWGOptions
	}{
		{"omitted options", live, nil, live},
		{"partial update", live, patch, domain.AmneziaWGOptions{"H1": "100-200", "Jc": "6"}},
		{"recreated link", nil, patch, domain.AmneziaWGOptions{"H1": "99", "Jc": "6"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			controller := &amneziaWGExtrasController{physical: domain.PhysicalInterface{ImportSource: domain.ControllerTypeAmneziaWG}}
			if tc.kernel != nil {
				controller.physical.SetExtras(domain.AmneziaWGInterfaceExtras{Options: tc.kernel})
			}
			db := &mockDB{iface: &domain.Interface{
				Identifier: "awg0", Backend: config.AmneziaWGBackendName, Type: domain.InterfaceTypeServer,
				AmneziaWG: stored,
			}}
			manager := Manager{
				cfg: &config.Config{}, db: db, bus: &mockBus{},
				wg: &ControllerManager{controllers: map[domain.InterfaceBackend]backendInstance{
					config.AmneziaWGBackendName: {Implementation: controller},
				}},
			}
			update := *db.iface
			update.AmneziaWG = tc.update
			ctx := domain.SetUserInfo(t.Context(), domain.SystemAdminContextUserInfo())
			manager.cfg.Backend.AmneziaWG.Enabled = true
			saved, _, err := backend.NewInterfaceService(manager.cfg, &manager).Update(ctx, update.Identifier, &update)
			require.NoError(t, err)
			require.Equal(t, tc.want, saved.AmneziaWG)
			require.Equal(t, tc.want, db.iface.AmneziaWG)
			require.Equal(t, domain.AmneziaWGInterfaceExtras{Options: tc.want}, controller.physical.GetExtras())
		})
	}
}

func TestRestoreSkipsDisabledAmneziaWG(t *testing.T) {
	iface := &domain.Interface{Identifier: "awg0", Backend: config.AmneziaWGBackendName}
	db := &mockDB{iface: iface}
	manager := Manager{db: db, wg: newBareControllerManager(&config.Config{})}
	manager.wg.controllers[config.LocalBackendName] = backendInstance{Implementation: &mockController{}}
	ctx := domain.SetUserInfo(t.Context(), domain.SystemAdminContextUserInfo())
	require.NoError(t, manager.RestoreInterfaceState(ctx, true))
	require.Nil(t, manager.wg.GetController(*iface))
	require.Nil(t, db.iface.Disabled)
}
