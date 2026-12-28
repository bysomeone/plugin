package neutrino

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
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
	"google.golang.org/grpc"
)

func TestGuardianNotReadyClassification(t *testing.T) {
	for _, msg := range []string{
		"ErrGetGuardianNodeAddress",
		"ErrInvalidGuardianCommitter",
		"ErrGuardianNodeGroupUnavailable",
		"ErrIllegalCommitAddress",
		"invalid guardian committer",
		"get guardian node address error",
	} {
		err := classifyGuardianNotReady(errors.New("executor: " + msg))
		require.True(t, IsWaitingForGuardianNodeGroup(err), "message %q must classify as guardian wait", msg)
	}
	other := classifyGuardianNotReady(errors.New("connection refused"))
	require.False(t, IsWaitingForGuardianNodeGroup(other))
	require.Equal(t, "connection refused", other.Error())
}

func newGuardianQueryMock(t *testing.T, title string, addrs string, titleDecodeErr bool) *typesmocks.Chain33Client {
	t.Helper()
	chain := &typesmocks.Chain33Client{}
	chain.On("GetFork", mock.Anything, mock.Anything).Return(&types.Int64{Data: 0}, nil)
	chain.On("QueryChain", mock.Anything, mock.Anything).Return(
		func(_ context.Context, exec *types.ChainExecutor, _ ...grpc.CallOption) (*types.Reply, error) {
			switch exec.GetFuncName() {
			case "GetGuardianParachainTitle":
				if titleDecodeErr {
					return &types.Reply{IsOk: true, Msg: types.Encode(&types.Int64{Data: 1})}, nil
				}
				return &types.Reply{IsOk: true, Msg: types.Encode(&types.ReplyString{Data: title})}, nil
			case "GetNodeGroupAddrs":
				return &types.Reply{IsOk: true, Msg: types.Encode(&types.ReplyConfig{Value: addrs})}, nil
			default:
				return &types.Reply{IsOk: true, Msg: types.Encode(&types.Int64{Data: 6})}, nil
			}
		}, nil)
	return chain
}

func TestGuardianPrecheckMembership(t *testing.T) {
	t.Run("member passes", func(t *testing.T) {
		n := &neutrinoClient{ctx: context.Background(), commitAddr: "myAddr",
			mainChainGrpc: newGuardianQueryMock(t, "user.p.g.", "otherAddr,myAddr", false)}
		require.NoError(t, n.requireGuardianMembershipReady())
	})
	t.Run("non-member waits", func(t *testing.T) {
		n := &neutrinoClient{ctx: context.Background(), commitAddr: "myAddr",
			mainChainGrpc: newGuardianQueryMock(t, "user.p.g.", "otherAddr", false)}
		err := n.requireGuardianMembershipReady()
		require.True(t, IsWaitingForGuardianNodeGroup(err), "err=%v", err)
	})
	t.Run("empty group waits", func(t *testing.T) {
		n := &neutrinoClient{ctx: context.Background(), commitAddr: "myAddr",
			mainChainGrpc: newGuardianQueryMock(t, "user.p.g.", "", false)}
		err := n.requireGuardianMembershipReady()
		require.True(t, IsWaitingForGuardianNodeGroup(err), "err=%v", err)
	})
	t.Run("unavailable title query falls back to executor", func(t *testing.T) {
		n := &neutrinoClient{ctx: context.Background(), commitAddr: "myAddr",
			mainChainGrpc: newGuardianQueryMock(t, "", "", true)}
		require.NoError(t, n.requireGuardianMembershipReady())
	})
}

// TestSubmitMainChainTx_guardianWaitSkipsSignAndErrorLog: when the guardian group is missing the
// commit address, the central submit path must not create/sign a tx and must not log ERROR.
func TestSubmitMainChainTx_guardianWaitSkipsSignAndErrorLog(t *testing.T) {
	buf := captureNeutrinoLog(t)
	chain := newGuardianQueryMock(t, "user.p.g.", "otherAddr", false)
	n := &neutrinoClient{ctx: context.Background(), mainChainGrpc: chain, commitAddr: "myAddr"}
	_, err := n.submitMainChainTx(rtypes.RgbxX, rtypes.NameConfirmAction, &rtypes.ConfirmTx{})
	require.True(t, IsWaitingForGuardianNodeGroup(err), "err=%v", err)
	chain.AssertNotCalled(t, "CreateTransaction", mock.Anything, mock.Anything)
	chain.AssertNotCalled(t, "SendTransaction", mock.Anything, mock.Anything)
	out := buf.String()
	require.NotContains(t, out, "lvl=eror", "guardian waiting must not log ERROR")
	require.Contains(t, out, "waiting for guardian node group membership")
}

// TestSendTx2MainChain_guardianErrorWaits: executor guardian rejection from SendTransaction is
// surfaced as the waiting sentinel.
func TestSendTx2MainChain_guardianErrorWaits(t *testing.T) {
	chain := &typesmocks.Chain33Client{}
	chain.On("GetFork", mock.Anything, mock.Anything).Return(&types.Int64{Data: 0}, nil)
	chain.On("SendTransaction", mock.Anything, mock.Anything).Return(
		(*types.Reply)(nil), errors.New("ErrGetGuardianNodeAddress"))
	n := &neutrinoClient{ctx: context.Background(), mainChainGrpc: chain}
	err := n.sendTx2MainChain(&types.Transaction{Execer: []byte(rtypes.RgbxX)})
	require.True(t, IsWaitingForGuardianNodeGroup(err), "err=%v", err)
}

func TestCheckBtcWithdrawConfirmDepth_Boundary(t *testing.T) {
	pending := newTestDepositPending(1, testDepositUserA, 1000, chainhash.Hash{0xe1}, 0)
	pending.blockHeight = 100
	n, _ := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	n.setBestBlock(&headerfs.BlockStamp{Height: 107})
	err := n.checkBtcWithdrawConfirmDepth(pending)
	require.True(t, IsWaitingForBtcConfirmDepth(err), "err=%v", err)
	require.False(t, IsWaitingForBtcDepositDepth(err))
	n.setBestBlock(&headerfs.BlockStamp{Height: 108})
	require.NoError(t, n.checkBtcWithdrawConfirmDepth(pending))

	n.bestBlock = nil
	err = n.checkBtcWithdrawConfirmDepth(pending)
	require.True(t, IsWaitingForBtcConfirmDepth(err), "missing best must fail closed")
}

func TestProcessWithdrawConfirm_depthWaitNoProofOrSubmit(t *testing.T) {
	buf := captureNeutrinoLog(t)
	blockHash := chainhash.Hash{0xe2}
	pending := newTestDepositPending(2, testDepositUserA, 1000, blockHash, 0)
	pending.blockHeight = 100
	pending.chain33WithdrawTxHash = []byte("burn-hash-1")
	n, attempts := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	n.setBestBlock(&headerfs.BlockStamp{Height: 107})
	var proofBuilds int
	n.bw.blockVerboseFn = func(*chainhash.Hash) (*btcjson.GetBlockVerboseResult, error) {
		proofBuilds++
		return nil, errors.New("should not build while waiting")
	}
	confirm := &confirmWithdraw{btcPending: pending}
	require.False(t, n.processWithdrawConfirm(confirm))
	require.Equal(t, 0, proofBuilds, "no SPV proof build while waiting for depth")
	require.Equal(t, 0, *attempts)
	require.Nil(t, confirm.confirmTx)
	require.Empty(t, n.bw.removePendingChan)
	out := buf.String()
	require.NotContains(t, out, "lvl=eror", "depth wait must not log ERROR")
	require.Contains(t, out, "waiting for btc confirmation depth")
}

func TestProcessWithdrawConfirm_reorgInvalidatesCachedConfirm(t *testing.T) {
	blockHash := chainhash.Hash{0xe3}
	pending := newTestDepositPending(3, testDepositUserA, 1000, blockHash, 0)
	pending.blockHeight = 100
	pending.chain33WithdrawTxHash = []byte("burn-hash-2")
	n, _ := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	n.setBestBlock(&headerfs.BlockStamp{Height: 108})
	burnHash := pending.chain33WithdrawTxHash
	action := &rtypes.RgbxAction{
		Ty: rtypes.TyWithdrawAsset,
		Value: &rtypes.RgbxAction_Withdraw{
			Withdraw: &rtypes.WithdrawAsset{AssetSymbol: rtypes.BTCSymbol},
		},
	}
	chain := &typesmocks.Chain33Client{}
	chain.On("QueryTransaction", mock.Anything, mock.Anything).Return(&types.TransactionDetail{
		Height: 1, Index: 0,
		Tx: &types.Transaction{Execer: []byte(rtypes.RgbxX), Payload: types.Encode(action)},
	}, nil)
	chain.On("QueryChain", mock.Anything, mock.Anything).Return(
		func(_ context.Context, req *types.ChainExecutor, _ ...grpc.CallOption) (*types.Reply, error) {
			switch req.GetFuncName() {
			case "GetPendingTx":
				return &types.Reply{IsOk: true, Msg: types.Encode(&rtypes.PendingTx{TxHash: burnHash})}, nil
			case "GetCrossChainInfo":
				return &types.Reply{IsOk: true, Msg: types.Encode(&rtypes.CrossChainInfo{
					TssAddress: "addr", Pubkey: []byte{1}, AssetKind: uint32(rtypes.CrossChainAssetBtc),
				})}, nil
			default:
				return &types.Reply{IsOk: true, Msg: types.Encode(&types.Int64{Data: 6})}, nil
			}
		}, nil)
	chain.On("CreateTransaction", mock.Anything, mock.Anything).Return(
		func(_ context.Context, in *types.CreateTxIn, _ ...grpc.CallOption) (*types.UnsignTx, error) {
			tx := &types.Transaction{Execer: in.GetExecer(), Payload: in.GetPayload()}
			return &types.UnsignTx{Data: types.Encode(tx)}, nil
		}, nil)
	chain.On("GetProperFee", mock.Anything, mock.Anything).Return(&types.ReplyProperFee{ProperFee: 1000}, nil)
	chain.On("GetFork", mock.Anything, mock.Anything).Return(&types.Int64{Data: 0}, nil)
	chain.On("SendTransaction", mock.Anything, mock.Anything).Return(&types.Reply{IsOk: true}, nil)
	n.mainChainGrpc = chain

	old := &rtypes.ConfirmTx{
		ActionType: rtypes.TyWithdrawAsset,
		TxHash:     pending.chain33WithdrawTxHash,
		BtcTxProof: &rtypes.BtcTxProof{
			BlockHash:   "old-orphan-block",
			BlockHeight: 99,
		},
	}
	confirm := &confirmWithdraw{
		btcPending:          pending,
		pendingTxBlockIndex: &rtypes.TxBlockIndex{BlockHeight: 10, TxIndex: 1},
		confirmTx:           old,
	}
	n.rgbx = newRGBX()
	var proofBuilds int
	n.bw.coinbaseTxFn = func(*chainhash.Hash) ([]byte, error) { return proofTestCoinbaseRawNoFail(), nil }
	n.bw.blockVerboseFn = func(*chainhash.Hash) (*btcjson.GetBlockVerboseResult, error) {
		proofBuilds++
		return &btcjson.GetBlockVerboseResult{
			Height: 100, Time: 1, Tx: []string{proofTestCoinbaseID(), pending.txHash.String()},
		}, nil
	}
	require.True(t, n.processWithdrawConfirm(confirm))
	require.Equal(t, 1, proofBuilds, "stale cached confirm proof must be rebuilt after a reorg")
	require.NotNil(t, confirm.confirmTx)
	require.Equal(t, blockHash.String(), confirm.confirmTx.GetBtcTxProof().GetBlockHash(),
		"submitted confirm must carry the rebuilt proof, not the stale orphan block")

	require.False(t, withdrawConfirmMatchesBlock(old, n.bw.snapshotPending(pending)))
	fresh := &rtypes.ConfirmTx{BtcTxProof: &rtypes.BtcTxProof{
		BlockHash:   blockHash.String(),
		BlockHeight: 100,
	}}
	require.True(t, withdrawConfirmMatchesBlock(fresh, n.bw.snapshotPending(pending)))
}

func TestBtcDepositTxHeight_pendingAndRPC(t *testing.T) {
	txHash := chainhash.Hash{0xe4}
	txid := txHash.String()

	t.Run("pending cache", func(t *testing.T) {
		bw := &btcWallet{pendingTxs: map[btcPendingKey]*btcPendingTx{
			{txHash: txHash}: {txHash: txHash, blockHeight: 321},
		}}
		n := &neutrinoClient{bw: bw}
		h, err := n.BtcDepositTxHeight(txid)
		require.NoError(t, err)
		require.Equal(t, uint64(321), h)
	})

	t.Run("RPC lookup", func(t *testing.T) {
		blockHash := chainhash.Hash{0xe5}
		bw := &btcWallet{
			txVerboseFn: func(h *chainhash.Hash) (*btcjson.TxRawResult, error) {
				require.Equal(t, txHash, *h)
				return &btcjson.TxRawResult{BlockHash: blockHash.String(), Confirmations: 3}, nil
			},
			blockHeaderVerboseFn: func(h *chainhash.Hash) (*btcjson.GetBlockHeaderVerboseResult, error) {
				require.Equal(t, blockHash, *h)
				return &btcjson.GetBlockHeaderVerboseResult{Height: 456}, nil
			},
		}
		n := &neutrinoClient{bw: bw}
		h, err := n.BtcDepositTxHeight(txid)
		require.NoError(t, err)
		require.Equal(t, uint64(456), h)
	})

	t.Run("RPC takes priority over stale pending cache", func(t *testing.T) {
		blockHash := chainhash.Hash{0xe7}
		bw := &btcWallet{
			pendingTxs: map[btcPendingKey]*btcPendingTx{
				{txHash: txHash}: {txHash: txHash, blockHeight: 100},
			},
			txVerboseFn: func(*chainhash.Hash) (*btcjson.TxRawResult, error) {
				return &btcjson.TxRawResult{BlockHash: blockHash.String(), Confirmations: 5}, nil
			},
			blockHeaderVerboseFn: func(*chainhash.Hash) (*btcjson.GetBlockHeaderVerboseResult, error) {
				return &btcjson.GetBlockHeaderVerboseResult{Height: 456}, nil
			},
		}
		n := &neutrinoClient{bw: bw}
		h, err := n.BtcDepositTxHeight(txid)
		require.NoError(t, err)
		require.Equal(t, uint64(456), h, "RPC height must win over a stale cached height")
	})

	t.Run("RPC failure falls back to pending cache", func(t *testing.T) {
		bw := &btcWallet{
			pendingTxs: map[btcPendingKey]*btcPendingTx{
				{txHash: txHash}: {txHash: txHash, blockHeight: 321},
			},
			txVerboseFn: func(*chainhash.Hash) (*btcjson.TxRawResult, error) {
				return nil, errors.New("rpc unavailable")
			},
		}
		n := &neutrinoClient{bw: bw}
		h, err := n.BtcDepositTxHeight(txid)
		require.NoError(t, err)
		require.Equal(t, uint64(321), h)
	})

	t.Run("unconfirmed fails", func(t *testing.T) {
		bw := &btcWallet{
			txVerboseFn: func(*chainhash.Hash) (*btcjson.TxRawResult, error) {
				return &btcjson.TxRawResult{BlockHash: "", Confirmations: 0}, nil
			},
		}
		n := &neutrinoClient{bw: bw}
		_, err := n.BtcDepositTxHeight(txid)
		require.Error(t, err)
	})
}

func TestTssWaitingClassificationAndNoErrorLog(t *testing.T) {
	require.True(t, isTssTransientWaiting(errors.New("sidecar unavailable")))
	require.True(t, isTssTransientWaiting(fmt.Errorf("%w: x", rtypes.ErrWaitingForMainChainForkActivation)))
	require.True(t, isTssTransientWaiting(fmt.Errorf("%w: x", ErrWaitingForGuardianNodeGroup)))
	require.True(t, isTssTransientWaiting(errors.New("sidecar synced height too low: 1 < 2")))
	require.False(t, isTssTransientWaiting(errors.New("signature invalid")))

	buf := captureNeutrinoLog(t)
	ts := newTssService(&neutrinoClient{})
	ts.logSignNotifyErr("handleRgb20DepositSign", transactionTypeRgb20Deposit, errors.New("sidecar unavailable"))
	out := buf.String()
	require.NotContains(t, out, "lvl=eror", "sidecar waiting must not log ERROR")
	require.Contains(t, out, "waiting state")

	// DKG pending notification is also Debug, not ERROR.
	ts.handleSignNotify(&types.TopicData{Topic: tssSignNotifyTopic})
	out = buf.String()
	require.NotContains(t, out, "lvl=eror", "DKG pending must not log ERROR")
}

func TestGetMainChainHeight_boundedAndRateLimited(t *testing.T) {
	buf := captureNeutrinoLog(t)
	chain := &typesmocks.Chain33Client{}
	chain.On("GetLastHeader", mock.Anything, mock.Anything).Return((*types.Header)(nil), errors.New("rpc down"))
	n := &neutrinoClient{ctx: context.Background(), mainChainGrpc: chain}
	require.Equal(t, int64(0), n.getMainChainHeight())
	require.Equal(t, int64(0), n.getMainChainHeight())
	out := buf.String()
	require.NotContains(t, out, "lvl=eror", "repeated height failures must not log ERROR")
	require.Equal(t, 1, strings.Count(out, "getMainChainHeight query failed"),
		"repeated failures within the rate-limit window log once")
}

func TestBumpWithdrawFeeRetryPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	_, db, err := openWalletDB(dir, "bump-retry.db")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	n := &neutrinoClient{}
	n.neutrinoCfg.Database = db
	item := &rtypes.BumpWithdrawFeeItem{
		TxHash:           []byte{0x01},
		WithdrawalTxHash: []byte{0x02},
		FeeRate:          12,
	}
	p := &bumpWithdrawFeeProcessor{
		persistRetry: n.persistBumpWithdrawFeeRetry,
		clearRetry:   n.clearBumpWithdrawFeeRetry,
	}
	now := time.Now()
	p.enqueueRetry(item, now)

	loaded := n.loadBumpWithdrawFeeRetries()
	require.Len(t, loaded, 1)
	require.Equal(t, item.GetTxHash(), loaded[0].GetTxHash())
	require.Equal(t, int64(12), loaded[0].GetFeeRate())

	// A restored retry succeeds and is removed from the persistent set.
	p2 := &bumpWithdrawFeeProcessor{
		handle:     func(*rtypes.BumpWithdrawFeeItem) error { return nil },
		clearRetry: n.clearBumpWithdrawFeeRetry,
	}
	p2.enqueueRetry(item, now)
	p2.retryPending(now.Add(time.Hour))
	require.Empty(t, p2.retrying)
	require.Empty(t, n.loadBumpWithdrawFeeRetries())
}

func TestPendingSnapshotConcurrentMutation(t *testing.T) {
	hash := chainhash.Hash{0xe8}
	pending := &btcPendingTx{txHash: hash, txType: transactionTypeWithdraw, blockHeight: -1}
	bw := &btcWallet{pendingTxs: map[btcPendingKey]*btcPendingTx{{txHash: hash}: pending}}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			bw.updatePendingBlock(hash, int32(i%100)-1, hash)
			bw.handleUnminedTransaction(hash)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			_ = bw.snapshotPending(pending)
		}
	}()
	wg.Wait()
}

func TestWaitLogLimiterBoundedAndPrunes(t *testing.T) {
	l := &waitLogLimiter{}
	for i := 0; i < waitLogLimiterMaxEntries*4; i++ {
		l.allow(fmt.Sprintf("key-%d", i), time.Hour)
	}
	l.mu.Lock()
	n := len(l.last)
	l.mu.Unlock()
	require.LessOrEqual(t, n, waitLogLimiterMaxEntries)

	require.True(t, l.allow("short", time.Millisecond))
	time.Sleep(2 * time.Millisecond)
	require.True(t, l.allow("short", time.Millisecond), "expired entries must be pruned")

	// Mixed intervals: a short-interval call must not prune a still-active long-interval key.
	require.True(t, l.allow("long", time.Hour))
	require.True(t, l.allow("short-2", time.Millisecond))
	time.Sleep(2 * time.Millisecond)
	require.True(t, l.allow("short-2", time.Millisecond))
	require.False(t, l.allow("long", time.Hour), "long entry must survive short-interval pruning")

	// TSS sign-notify wait categories are bounded, not derived from full error text.
	a := fmt.Errorf("%w: symbol=BTC", ErrWaitingForGuardianNodeGroup)
	b := fmt.Errorf("%w: symbol=OTHER height=123", ErrWaitingForGuardianNodeGroup)
	require.Equal(t, tssWaitLogCategory(a), tssWaitLogCategory(b))
	require.Equal(t, "sidecar-unavailable",
		tssWaitLogCategory(errors.New("validate: sidecar unavailable for receive xyz")))
}

func TestRgb20SidecarSyncWaitSentinel(t *testing.T) {
	require.True(t, rgb20.IsWaitingForSidecarSync(errors.New("sidecar synced height too low: 1 < 2")))
	require.False(t, rgb20.IsWaitingForSidecarSync(errors.New("something else")))
}

// TestEmptyPendingCacheConfirmedHeightNoPoison covers H4: an empty pending cache must not make
// the confirm payload carry MaxInt64-1 (which would poison the executor's confirmed-height and
// stop pullPendingTx forever after a restart).
func TestEmptyPendingCacheConfirmedHeightNoPoison(t *testing.T) {
	r := newRGBX()
	require.Equal(t, int64(0), r.confirmedBlockHeightForConfirm(), "empty cache must yield 0")
	pendTx := &rtypes.PendingTx{
		ActionType:    rtypes.TyWithdrawAsset,
		TxBlockHeight: 500,
		TxIndex:       3,
		TxHash:        []byte{0xaa},
	}
	confirm, err := r.createConfirmPayload(&utxoSpendInfo{pendingTxHash: "p", timeout: true}, pendTx)
	require.NoError(t, err)
	require.Equal(t, int64(0), confirm.ConfirmedBlockHeight)
	require.Less(t, confirm.ConfirmedBlockHeight, pendTx.TxBlockHeight)

	// Non-empty cache ALWAYS uses minPendingHeight - 1, even when a poisoned/loaded value is
	// higher (heals an already-poisoned localdb).
	r.pendingCache.addTx("a", &rtypes.PendingTx{TxBlockHeight: 100})
	r.pendingTxConfirmedHeight = int64(math.MaxInt64 - 1)
	require.Equal(t, int64(99), r.confirmedBlockHeightForConfirm())
	r.pendingTxConfirmedHeight = 500
	require.Equal(t, int64(99), r.confirmedBlockHeightForConfirm(),
		"non-empty cache must not return a value above minPendingHeight - 1")

	// Empty cache keeps the last known sane value; never jump to MaxInt64-1.
	r.pendingCache.removeTx("a")
	r.pendingTxConfirmedHeight = 99
	require.Equal(t, int64(99), r.confirmedBlockHeightForConfirm())
	r.pendingTxConfirmedHeight = int64(math.MaxInt64 - 1)
	require.Equal(t, int64(0), r.confirmedBlockHeightForConfirm(),
		"poisoned stored height must not survive an empty-cache call")

	// Native BTC withdraw confirm builder uses the same safe helper.
	pending := newTestDepositPending(4, testDepositUserA, 1000, chainhash.Hash{0xe6}, 0)
	pending.blockHeight = 100
	pending.chain33WithdrawTxHash = []byte("burn-h3")
	bw := &btcWallet{
		coinbaseTxFn: func(*chainhash.Hash) ([]byte, error) { return proofTestCoinbaseRawNoFail(), nil },
		blockVerboseFn: func(*chainhash.Hash) (*btcjson.GetBlockVerboseResult, error) {
			return &btcjson.GetBlockVerboseResult{Height: 100, Time: 1, Tx: []string{proofTestCoinbaseID(), pending.txHash.String()}}, nil
		},
	}
	n := &neutrinoClient{bw: bw, rgbx: newRGBX()}
	built := n.buildWithdrawConfirm(pending, &rtypes.TxBlockIndex{BlockHeight: 500, TxIndex: 1})
	require.NotNil(t, built)
	require.Equal(t, int64(0), built.ConfirmedBlockHeight)
	pullStart := built.ConfirmedBlockHeight + 1
	require.LessOrEqual(t, pullStart, pendTx.TxBlockHeight)
}

// TestConfirmedHeightHealingResetsLivePullCursor: healing a poisoned or too-high confirmed
// height must also repair the in-process pull cursor and signal pullPendingTx to reset.
func TestConfirmedHeightHealingResetsLivePullCursor(t *testing.T) {
	r := newRGBX()
	r.setLoadedConfirmedHeight(int64(math.MaxInt64 - 1))
	require.Equal(t, int64(0), r.currentPullHeight(), "poisoned loaded cursor must be clamped before pull starts")
	require.Equal(t, int64(0), r.pendingTxConfirmedHeight)
	r.setLoadedConfirmedHeight(50)
	require.Equal(t, int64(51), r.currentPullHeight())

	// Poisoned stored value + non-empty cache heals to min-1 and resets the live pull cursor.
	r.pendingCache.addTx("a", &rtypes.PendingTx{TxBlockHeight: 100})
	r.confirmedHeightMu.Lock()
	r.pendingTxConfirmedHeight = int64(math.MaxInt64 - 1)
	r.pendingTxPullHeight = int64(math.MaxInt64)
	r.confirmedHeightMu.Unlock()
	require.Equal(t, int64(99), r.confirmedBlockHeightForConfirm())
	require.Equal(t, int64(100), r.currentPullHeight())
	select {
	case start := <-r.pullCursorResetChan:
		require.Equal(t, int64(100), start)
	default:
		t.Fatal("expected a live pull-cursor reset signal")
	}

	// A sane previously-loaded value above the new candidate also heals downward.
	r.confirmedHeightMu.Lock()
	r.pendingTxConfirmedHeight = 500
	r.confirmedHeightMu.Unlock()
	require.Equal(t, int64(99), r.confirmedBlockHeightForConfirm())
	require.Equal(t, int64(100), r.currentPullHeight())
	select {
	case start := <-r.pullCursorResetChan:
		require.Equal(t, int64(100), start)
	default:
		t.Fatal("expected a downward pull-cursor reset signal")
	}
}

func TestPendingProofBuildRaceWithMonitorUpdates(t *testing.T) {
	blockHash := chainhash.Hash{0xf1}
	pending := newTestDepositPending(7, testDepositUserA, 1000, blockHash, 0)
	pending.blockHeight = 100
	pending.chain33WithdrawTxHash = []byte("burn-race")
	n, _ := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	n.setBestBlock(&headerfs.BlockStamp{Height: 1000})
	n.bw.pendingMu.Lock()
	n.bw.pendingTxs = map[btcPendingKey]*btcPendingTx{pendingKeyOf(pending): pending}
	n.bw.pendingMu.Unlock()
	n.bw.removePendingChan = make(chan btcPendingKey, 2048)
	n.bw.blockVerboseFn = func(*chainhash.Hash) (*btcjson.GetBlockVerboseResult, error) {
		return &btcjson.GetBlockVerboseResult{Height: 100, Time: 1, Tx: []string{pending.txHash.String()}}, nil
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 400; i++ {
			if i%3 == 0 {
				n.bw.updatePendingBlock(pending.txHash, -1, blockHash)
				n.bw.handleUnminedTransaction(pending.txHash)
			} else {
				n.bw.updatePendingBlock(pending.txHash, int32(100+i%2), blockHash)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 400; i++ {
			snap := n.bw.snapshotPending(pending)
			if snap.blockHeight > 0 && snap.tx != nil {
				_, _ = n.bw.buildTxExistenceProofFromSnapshot(snap)
				_, _ = n.buildSpvFromPendingSnapshot(snap)
				_ = n.buildWithdrawConfirmFromSnapshot(snap, &rtypes.TxBlockIndex{BlockHeight: 10, TxIndex: 1})
			}
			_ = n.commitDepositTx(pending)
		}
	}()
	wg.Wait()
}

func TestProcessWithdrawConfirm_nilPendingDoesNotPanic(t *testing.T) {
	n, _ := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	n.bw.removePendingChan = make(chan btcPendingKey, 4)
	require.True(t, n.processWithdrawConfirm(nil))
	require.True(t, n.processWithdrawConfirm(&confirmWithdraw{}))
}

func TestProcessWithdrawConfirm_confirmedCleanupBeforeGates(t *testing.T) {
	blockHash := chainhash.Hash{0xf2}
	pending := newTestDepositPending(8, testDepositUserA, 1000, blockHash, 0)
	pending.blockHeight = 100
	pending.chain33WithdrawTxHash = []byte("burn-confirmed")
	n, _ := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	require.NoError(t, n.setWithdrawState(pending.chain33WithdrawTxHash, withdrawStatusConfirmed))
	n.bestBlock = nil // depth gate would fail closed if reached
	// Guardian group without our member (commitAddr empty -> skip precheck anyway; group mock returns nonmember).
	n.mainChainGrpc = newGuardianQueryMock(t, "user.p.g.", "otherAddr", false)
	n.commitAddr = "myAddr"
	require.True(t, n.processWithdrawConfirm(&confirmWithdraw{btcPending: pending}))
	require.Len(t, n.bw.removePendingChan, 1, "confirmed cleanup must remove pending before guardian/depth gates")
}

func TestBtcUtxoConfirmDepthGate(t *testing.T) {
	n, _ := newDepositSubmitTestClient(t, func(*rtypes.DepositAsset) error { return nil })
	require.True(t, IsWaitingForBtcConfirmDepth(n.checkBtcUtxoConfirmDepth(0)))

	r := newRGBX()
	r.client = n
	n.setBestBlock(&headerfs.BlockStamp{Height: 107})
	req := &confirmRequest{
		spendingInfo: &utxoSpendInfo{spendingHeight: 100, pendingTxHash: "pending-utxo"},
		pendTx:       &rtypes.PendingTx{ActionType: rtypes.TyDepositAsset},
	}
	err := r.commitPendingTx(req)
	require.True(t, IsWaitingForBtcConfirmDepth(err), "err=%v", err)
	require.False(t, IsBtcDepthGateUnavailable(err))

	buf := captureNeutrinoLog(t)
	r.logCommitPendingTxErr("commitPendingTx", "pending-utxo", err)
	out := buf.String()
	require.NotContains(t, out, "lvl=eror", "UTXO confirm depth wait must not log ERROR")
	require.Contains(t, out, "waiting")

	buf.Reset()
	unavailable := fmt.Errorf("%w: %w: query failed", ErrWaitingForBtcConfirmDepth, ErrBtcDepthGateUnavailable)
	r.logCommitPendingTxErr("commitPendingTx", "pending-utxo", unavailable)
	r.logCommitPendingTxErr("commitPendingTx", "pending-utxo", unavailable)
	out = buf.String()
	require.NotContains(t, out, "lvl=eror")
	require.Contains(t, out, "lvl=warn")
	require.Equal(t, 1, strings.Count(out, "cannot evaluate the btc confirmation depth"))
}

func TestBumpWithdrawFeeTerminalPendingAndRestore(t *testing.T) {
	item := &rtypes.BumpWithdrawFeeItem{TxHash: []byte{0x1}, WithdrawalTxHash: []byte{0x2}, FeeRate: 10}
	h := &bumpWithdrawFeeHandler{deps: bumpWithdrawFeeHandlerDeps{
		getPending: func([]byte) (*rtypes.PendingTx, error) { return nil, types.ErrNotFound },
	}}
	require.NoError(t, h.handle(item), "missing pending must be terminal skip, not endless retry")
	h2 := &bumpWithdrawFeeHandler{deps: bumpWithdrawFeeHandlerDeps{
		getPending: func([]byte) (*rtypes.PendingTx, error) { return nil, errors.New("rpc down") },
	}}
	require.Error(t, h2.handle(item), "transient lookup errors must remain retryable")

	persists := 0
	p := &bumpWithdrawFeeProcessor{persistRetry: func(*rtypes.BumpWithdrawFeeItem) error {
		persists++
		return nil
	}}
	p.enqueueRestored(item, time.Now())
	require.Equal(t, 0, persists, "restoring persisted retry must not re-persist")
	require.Len(t, p.retrying, 1)
}

func TestGuardianGroupMissingErrNarrowed(t *testing.T) {
	require.True(t, isGuardianGroupMissingErr(errors.New("ErrTitleNotExist: title")))
	require.True(t, isGuardianGroupMissingErr(errors.New("title not exist")))
	require.True(t, isGuardianGroupMissingErr(errors.New("guardian node group not found")))
	require.False(t, isGuardianGroupMissingErr(errors.New("file not found")))
	require.False(t, isGuardianGroupMissingErr(errors.New("peer not found")))
}

func TestBtcVerboseBlockHashAlignedChecks(t *testing.T) {
	goodHash := chainhash.Hash{0xf3}
	_, err := btcVerboseBlockHash(&btcjson.TxRawResult{BlockHash: goodHash.String(), Confirmations: 0})
	require.Error(t, err, "unconfirmed tx must be rejected by shared check")
	_, err = btcVerboseBlockHash(&btcjson.TxRawResult{BlockHash: "", Confirmations: 3})
	require.Error(t, err)
	h, err := btcVerboseBlockHash(&btcjson.TxRawResult{BlockHash: goodHash.String(), Confirmations: 3})
	require.NoError(t, err)
	require.Equal(t, goodHash, h)
	_, err = nCheckBtcDepositTxHeightUnconfirmed(t)
	require.Error(t, err)
}

func nCheckBtcDepositTxHeightUnconfirmed(t *testing.T) (uint64, error) {
	t.Helper()
	hash := chainhash.Hash{0xf4}
	bw := &btcWallet{
		txVerboseFn: func(*chainhash.Hash) (*btcjson.TxRawResult, error) {
			return &btcjson.TxRawResult{BlockHash: hash.String(), Confirmations: 0}, nil
		},
	}
	n := &neutrinoClient{bw: bw}
	return n.BtcDepositTxHeight(hash.String())
}
