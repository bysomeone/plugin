package neutrino

import (
	"errors"
	"fmt"

	"github.com/33cn/plugin/plugin/dapp/lightclient/rpc/lightclient/neutrino/rgb20"
)

// ErrWaitingForBtcDepositDepth is the sentinel returned when the local BTC best height has not
// yet reached the depth required by the main-chain rgbx executor. It is a waiting state, not a
// failure: the pending deposit stays in the retry list and is retried on the normal ticker.
var ErrWaitingForBtcDepositDepth = errors.New("btc deposit waiting for on-chain confirmations")

// ErrWaitingForBtcConfirmDepth is the analogous waiting sentinel for the withdrawal confirm path
// (the executor also requires N confirmations on the submitted header chain there).
var ErrWaitingForBtcConfirmDepth = errors.New("btc withdrawal confirm waiting for on-chain confirmations")

// IsWaitingForBtcDepositDepth reports whether err is (or wraps) the depth-pending sentinel.
func IsWaitingForBtcDepositDepth(err error) bool {
	return errors.Is(err, ErrWaitingForBtcDepositDepth)
}

// IsWaitingForBtcConfirmDepth reports whether err is (or wraps) the confirm-depth sentinel.
func IsWaitingForBtcConfirmDepth(err error) bool {
	return errors.Is(err, ErrWaitingForBtcConfirmDepth)
}

// ErrBtcDepthGateUnavailable marks a depth-gate failure where the inputs could not be evaluated
// (local best unavailable, min-confirmations query failed, or required-height overflow). The
// action is still withheld fail-closed, but callers should surface this as a rate-limited Warning
// rather than silently treating it like an ordinary depth wait.
var ErrBtcDepthGateUnavailable = errors.New("btc depth gate unavailable")

// IsBtcDepthGateUnavailable reports whether err means the gate inputs could not be evaluated.
func IsBtcDepthGateUnavailable(err error) bool {
	return errors.Is(err, ErrBtcDepthGateUnavailable)
}

func (n *neutrinoClient) pendingSnapshot(pendingTx *btcPendingTx) btcPendingSnapshot {
	if n.bw != nil {
		return n.bw.snapshotPending(pendingTx)
	}
	return snapshotOfPending(pendingTx)
}

// checkBtcDepositDepth is the local pre-submit depth gate for the native BTC deposit path.
//
// The header relay only submits headers up to best - B (B = cfg.BlockConfirmations) and the
// main-chain executor requires N (minBtcConfirmations) confirmations on the submitted chain,
// so submitting before best >= H + B + N - 1 is guaranteed to be rejected with
// ErrInsufficientBtcConfirmations. Waiting locally avoids wasted proof builds and submission
// retries until the depth is actually met.
//
// Fail-closed: an unavailable local best height or min-confirmations query returns the waiting
// sentinel so nothing is proved or submitted.
func (n *neutrinoClient) checkBtcDepositDepth(pendingTx *btcPendingTx) error {
	if pendingTx == nil {
		return fmt.Errorf("%w: pending tx data missing", ErrWaitingForBtcDepositDepth)
	}
	snap := n.pendingSnapshot(pendingTx)
	return n.checkBtcActionDepth(snap.blockHeight, ErrWaitingForBtcDepositDepth)
}

// checkBtcWithdrawConfirmDepth is the same depth gate for the withdrawal confirm path: the
// executor's checkWithdrawConfirm also requires canonical BTC tip >= H + N - 1.
func (n *neutrinoClient) checkBtcWithdrawConfirmDepth(pendingTx *btcPendingTx) error {
	if pendingTx == nil {
		return fmt.Errorf("%w: pending tx data missing", ErrWaitingForBtcConfirmDepth)
	}
	snap := n.pendingSnapshot(pendingTx)
	return n.checkBtcActionDepth(snap.blockHeight, ErrWaitingForBtcConfirmDepth)
}

// checkBtcUtxoConfirmDepth is the same depth gate for the native UTXO confirmation path
// (rescanUtxo → commitPendingTx), whose proof height is the BTC spending tx height.
func (n *neutrinoClient) checkBtcUtxoConfirmDepth(spendingHeight uint32) error {
	if spendingHeight == 0 {
		return fmt.Errorf("%w: btc spending tx is not in a block yet", ErrWaitingForBtcConfirmDepth)
	}
	return n.checkBtcActionDepthProofHeight(uint64(spendingHeight), ErrWaitingForBtcConfirmDepth)
}

func (n *neutrinoClient) checkBtcActionDepth(blockHeight int32, waitingSentinel error) error {
	if blockHeight <= 0 {
		// Unmined / reorg-reset pending tx (blockHeight = -1): this is a normal wait, not a
		// permanent error; retry on the next tick until the tx is mined again.
		return fmt.Errorf("%w: pending tx is not in a block yet (blockHeight=%d)", waitingSentinel, blockHeight)
	}
	return n.checkBtcActionDepthProofHeight(uint64(blockHeight), waitingSentinel)
}

func (n *neutrinoClient) checkBtcActionDepthProofHeight(proofHeight uint64, waitingSentinel error) error {
	best := n.getBestBlock()
	if best == nil || best.Height <= 0 {
		return fmt.Errorf("%w: %w: local btc best height unavailable", waitingSentinel, ErrBtcDepthGateUnavailable)
	}
	minConfs, err := n.RgbxMinBtcConfirmations()
	if err != nil {
		return fmt.Errorf("%w: %w: on-chain rgbx min btc confirmations unavailable: %v",
			waitingSentinel, ErrBtcDepthGateUnavailable, err)
	}
	headerConfs := uint64(n.cfg.BlockConfirmations)
	required, ok := rgb20.RequiredSubmitHeight(proofHeight, headerConfs, minConfs)
	if !ok {
		return fmt.Errorf("%w: %w: overflow computing required best height (proofHeight=%d headerConfs=%d minConfs=%d)",
			waitingSentinel, ErrBtcDepthGateUnavailable, proofHeight, headerConfs, minConfs)
	}
	bestHeight := uint64(best.Height)
	if bestHeight < required {
		return fmt.Errorf("%w: best=%d required=%d proofHeight=%d headerConfs=%d minConfs=%d",
			waitingSentinel, bestHeight, required, proofHeight, headerConfs, minConfs)
	}
	return nil
}
