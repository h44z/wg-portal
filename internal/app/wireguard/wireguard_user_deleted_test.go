package wireguard

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/h44z/wg-portal/internal/config"
	"github.com/h44z/wg-portal/internal/domain"
)

type userDeletedTestDB struct {
	mockDB
	peers   []domain.Peer
	deleted []domain.PeerIdentifier
}

func (f *userDeletedTestDB) GetUserPeers(context.Context, domain.UserIdentifier) ([]domain.Peer, error) {
	return f.peers, nil
}

func (f *userDeletedTestDB) GetPeer(_ context.Context, id domain.PeerIdentifier) (*domain.Peer, error) {
	for i := range f.peers {
		if f.peers[i].Identifier == id {
			return &f.peers[i], nil
		}
	}
	return nil, domain.ErrNotFound
}

func (f *userDeletedTestDB) DeletePeer(_ context.Context, id domain.PeerIdentifier) error {
	f.deleted = append(f.deleted, id)
	return nil
}

func TestHandleUserDeletedEvent(t *testing.T) {
	newManager := func(deletePeers bool) (Manager, *userDeletedTestDB) {
		disabledAt := time.Now()
		peer := func(id string, disabled *time.Time) domain.Peer {
			return domain.Peer{
				Identifier: domain.PeerIdentifier(id), UserIdentifier: "user1", InterfaceIdentifier: "wg0",
				Disabled:  disabled,
				Interface: domain.PeerInterfaceConfig{KeyPair: domain.KeyPair{PublicKey: id}},
			}
		}
		db := &userDeletedTestDB{peers: []domain.Peer{
			peer(testPeerPublicKey, nil),
			peer("disabled", &disabledAt),
		}}

		cfg := &config.Config{}
		cfg.Core.DeletePeerAfterUserDeleted = deletePeers
		return Manager{
			cfg: cfg, bus: &mockBus{}, db: db,
			wg: &ControllerManager{controllers: map[domain.InterfaceBackend]backendInstance{
				config.LocalBackendName: {Implementation: &mockController{}},
			}},
		}, db
	}

	t.Run("delete peers", func(t *testing.T) {
		m, db := newManager(true)
		m.handleUserDeletedEvent(domain.User{Identifier: "user1"})
		assert.Equal(t, []domain.PeerIdentifier{testPeerPublicKey, "disabled"}, db.deleted)
	})

	t.Run("only disable peers", func(t *testing.T) {
		m, db := newManager(false)
		m.handleUserDeletedEvent(domain.User{Identifier: "user1"})
		assert.Empty(t, db.deleted)
		assert.Len(t, db.savedPeers, 1) // the disabled peer stays as it is
		assert.Equal(t, domain.DisabledReasonUserDeleted, db.savedPeers[testPeerPublicKey].DisabledReason)
	})
}
