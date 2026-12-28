package neutrino

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/33cn/chain33/types"
	typesmocks "github.com/33cn/chain33/types/mocks"
	"github.com/33cn/plugin/plugin/dapp/lightclient/rpc/lightclient/neutrino/rgb20"
	rtypes "github.com/33cn/plugin/plugin/dapp/rgbx/types"
	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/lightninglabs/neutrino/headerfs"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestBtcDepositRequiredSubmitHeight(t *testing.T) {
	tests := []struct {
		name        string
		proofHeight uint64
		headerConfs uint64
		minConfs    uint64
		want        uint64
		wantOK      bool
	}{
		{name: "B3 N6", proofHeight: 100, headerConfs: 3, minConfs: 6, want: 108, wantOK: true},
		{name: "B6 N6", proofHeight: 100, headerConfs: 6, minConfs: 6, want: 111, wantOK: true},
		{name: "zero B and N", proofHeight: 100, headerConfs: 0, minConfs: 0, want: 100, wantOK: true},
		{name: "zero B min only", proofHeight: 100, headerConfs: 0, minConfs: 1, want: 100, wantOK: true},
		{name: "B only", proofHeight: 1, headerConfs: 6, minConfs: 0, want: 6, wantOK: true},
		{name: "overflow proof height", proofHeight: math.MaxUint64, headerConfs: 1, minConfs: 1, want: 0, wantOK: false},
		{name: "overflow extra", proofHeight: 1, headerConfs: math.MaxUint64, minConfs: 2, want: 0, wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := rgb20.RequiredSubmitHeight(tc.proofHeight, tc.headerConfs, tc.minConfs)
			require.Equal(t, tc.wantOK, ok)
			if tc.wantOK {
				require.Equal(t, tc.want, got)
			}
		})
	}
}

func TestCheckBtcDepositDepth_failClosed(t *testing.T) {
	pending := newTestDepositPending(1, testDepositUserA, 1000, chainhash.Hash{0xd1}, 0)

	t.Run("nil best block", func(t *testing.T) {
		n, attempts := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
		n.bestBlock = nil
		err := n.commitDepositTx(pending)
		require.ErrorIs(t, err, ErrWaitingForBtcDepositDepth)
		require.True(t, IsWaitingForBtcDepositDepth(err))
		require.True(t, IsBtcDepthGateUnavailable(err), "nil best must be classified as gate unavailable")
		require.Equal(t, 0, *attempts)
		require.Nil(t, n.getDepositState(depositStateKey(pending.txHash, pending.chain33DepositAddress, pending.depositAmount)))
		require.Empty(t, n.bw.removePendingChan)
	})

	t.Run("min confirmations query error", func(t *testing.T) {
		n, attempts := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
		chain := &typesmocks.Chain33Client{}
		chain.On("GetFork", mock.Anything, mock.Anything).Return(&types.Int64{Data: 0}, nil)
		chain.On("QueryChain", mock.Anything, mock.Anything).Return((*types.Reply)(nil), errors.New("rpc down"))
		n.mainChainGrpc = chain
		err := n.commitDepositTx(pending)
		require.ErrorIs(t, err, ErrWaitingForBtcDepositDepth)
		require.True(t, IsBtcDepthGateUnavailable(err), "query failure must be classified as gate unavailable")
		require.Equal(t, 0, *attempts)
		require.Empty(t, n.bw.removePendingChan)
	})

	t.Run("unmined pending block height waits", func(t *testing.T) {
		n, attempts := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
		bad := *pending
		bad.blockHeight = -1
		err := n.commitDepositTx(&bad)
		require.Error(t, err)
		require.True(t, IsWaitingForBtcDepositDepth(err), "unmined height must be a waiting state, got %v", err)
		require.False(t, IsBtcDepthGateUnavailable(err))
		require.Equal(t, 0, *attempts)
	})
}

// TestCommitDepositTx_depthGateBoundary verifies the native BTC deposit path waits until the
// local best reaches H + B + N - 1, builds no SPV proof before that, and submits at the boundary.
func TestCommitDepositTx_depthGateBoundary(t *testing.T) {
	const proofHeight = 100
	// B=3, N=6 => required best = 100 + 3 + 6 - 1 = 108.
	blockHash := chainhash.Hash{0xd2}
	pending := newTestDepositPending(2, testDepositUserA, 1000, blockHash, 0)
	pending.blockHeight = proofHeight

	n, attempts := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	setDepositTestBlockVerbose(n.bw, map[chainhash.Hash][]string{blockHash: {pending.txHash.String()}})
	var proofBuilds int
	innerVerbose := n.bw.blockVerboseFn
	n.bw.blockVerboseFn = func(hash *chainhash.Hash) (*btcjson.GetBlockVerboseResult, error) {
		proofBuilds++
		return innerVerbose(hash)
	}

	n.setBestBlock(&headerfs.BlockStamp{Height: 107})
	err := n.commitDepositTx(pending)
	require.True(t, IsWaitingForBtcDepositDepth(err), "below required height must wait, got %v", err)
	require.Equal(t, 0, proofBuilds, "must not build the SPV proof before depth is reached")
	require.Equal(t, 0, *attempts, "must not submit before depth is reached")
	require.Nil(t, n.getDepositState(depositStateKey(pending.txHash, pending.chain33DepositAddress, pending.depositAmount)))
	require.Empty(t, n.bw.removePendingChan)

	n.setBestBlock(&headerfs.BlockStamp{Height: 108})
	require.NoError(t, n.commitDepositTx(pending))
	require.Equal(t, 1, proofBuilds)
	require.Equal(t, 1, *attempts)
	require.Equal(t, depositStatusProcessed,
		n.getDepositState(depositStateKey(pending.txHash, pending.chain33DepositAddress, pending.depositAmount)))
	require.Len(t, n.bw.removePendingChan, 1)
}

func TestDepositWatcherCommitError_depthPendingNotError(t *testing.T) {
	pending := newTestDepositPending(3, testDepositUserA, 1000, chainhash.Hash{0xd3}, 0)
	depthErr := fmt.Errorf("%w: best=107 required=108", ErrWaitingForBtcDepositDepth)

	t.Run("depth pending logs debug", func(t *testing.T) {
		buf := captureNeutrinoLog(t)
		(&neutrinoClient{}).logDepositWatcherCommitError("depositWatcher commitDepositTx", pending, depthErr)
		out := buf.String()
		require.Contains(t, out, "waiting for btc deposit confirmation depth")
		require.NotContains(t, out, "lvl=eror", "depth-pending must not log ERROR")
	})

	t.Run("genuine transient error still logs error", func(t *testing.T) {
		buf := captureNeutrinoLog(t)
		(&neutrinoClient{}).logDepositWatcherCommitError("depositWatcher commitDepositTx", pending, errors.New("connection refused"))
		out := buf.String()
		require.Contains(t, out, "connection refused")
		require.Contains(t, out, "lvl=eror", "genuine transient failures must keep ERROR logging")
	})

	t.Run("gate unavailable logs rate-limited warn", func(t *testing.T) {
		buf := captureNeutrinoLog(t)
		n := &neutrinoClient{}
		unavailable := fmt.Errorf("%w: %w: query failed", ErrWaitingForBtcDepositDepth, ErrBtcDepthGateUnavailable)
		n.logDepositWatcherCommitError("depositWatcher commitDepositTx", pending, unavailable)
		n.logDepositWatcherCommitError("depositWatcher commitDepositTx", pending, unavailable)
		out := buf.String()
		require.Contains(t, out, "cannot evaluate the btc confirmation depth")
		require.Contains(t, out, "lvl=warn")
		require.NotContains(t, out, "lvl=eror")
		require.Equal(t, 1, strings.Count(out, "cannot evaluate the btc confirmation depth"),
			"unavailable gate failures must be rate-limited")
	})
}

// TestDepositWatcher_depthPendingStaysPending verifies that when depth is insufficient the
// watcher does not settle/remove the pending deposit and logs at Debug instead of ERROR.
func TestDepositWatcher_depthPendingStaysPending(t *testing.T) {
	buf := captureNeutrinoLog(t)
	const proofHeight = 100
	blockHash := chainhash.Hash{0xd4}
	pending := newTestDepositPending(4, testDepositUserA, 1000, blockHash, 0)
	pending.blockHeight = proofHeight

	n, attempts := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	n.setBestBlock(&headerfs.BlockStamp{Height: 107}) // required 108 with B=3, N=6
	setDepositTestBlockVerbose(n.bw, map[chainhash.Hash][]string{blockHash: {pending.txHash.String()}})

	queried := make(chan struct{}, 4)
	chain := &typesmocks.Chain33Client{}
	chain.On("GetFork", mock.Anything, mock.Anything).Return(&types.Int64{Data: 0}, nil)
	chain.On("QueryChain", mock.Anything, mock.Anything).
		Run(func(mock.Arguments) {
			select {
			case queried <- struct{}{}:
			default:
			}
		}).
		Return(&types.Reply{IsOk: true, Msg: types.Encode(&types.Int64{Data: 6})}, nil)
	n.mainChainGrpc = chain

	ctx, cancel := context.WithCancel(context.Background())
	n.ctx = ctx
	n.bw.depositChan = make(chan *btcPendingTx, 4)
	n.bw.removePendingChan = make(chan btcPendingKey, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.depositWatcher()
	}()

	n.bw.depositChan <- pending
	select {
	case <-queried:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("depositWatcher did not run the depth gate")
	}
	cancel()
	<-done

	require.Equal(t, 0, *attempts, "must not submit while depth is insufficient")
	require.Nil(t, n.getDepositState(depositStateKey(pending.txHash, pending.chain33DepositAddress, pending.depositAmount)),
		"depth-pending deposit must remain unsettled (stays pending)")
	require.Empty(t, n.bw.removePendingChan, "depth-pending deposit must not be removed")
	out := buf.String()
	require.Contains(t, out, "waiting for btc deposit confirmation depth")
	require.False(t, strings.Contains(out, "lvl=eror"), "depth-pending must not log ERROR")
}
