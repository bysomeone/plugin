package rgb20

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectConcurrentSafe(t *testing.T) {
	mock := NewMockSidecar()
	seedMockAsset(mock, mockSidecarAssetID, 6)
	sock, cleanup := StartTestSidecar(t, mock)
	defer cleanup()
	adapter, err := NewAdapter(Config{
		SidecarAddr: sock,
		Contracts: []Contract{
			{Symbol: "RGB20_USDT", AssetID: mockSidecarAssetID, MinDeposit: 100, MinWithdraw: 100},
		},
		HeaderRelayConfirmations: 6,
	}, newMemStore())
	require.NoError(t, err)
	defer adapter.Stop()

	const workers = 8
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			errs <- adapter.Connect(context.Background())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.True(t, adapter.IsConnected())
}
