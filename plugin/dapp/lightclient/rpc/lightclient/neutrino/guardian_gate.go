package neutrino

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/33cn/chain33/types"
	ptypes "github.com/33cn/plugin/plugin/dapp/paracross/types"
	rtypes "github.com/33cn/plugin/plugin/dapp/rgbx/types"
)

// ErrWaitingForGuardianNodeGroup marks a chain submission that cannot proceed yet because the
// on-chain guardian node group is not available or the commit address is not a member (yet).
// The membership table is mutable chain state (paracross node join/quit), so this is a waiting
// precondition, not a permanent rejection.
var ErrWaitingForGuardianNodeGroup = errors.New("waiting for guardian node group membership")

// IsWaitingForGuardianNodeGroup reports whether err is (or wraps) the guardian-waiting sentinel.
func IsWaitingForGuardianNodeGroup(err error) bool {
	return errors.Is(err, ErrWaitingForGuardianNodeGroup)
}

// isWaitingForChainGate reports whether err is either chain-submission waiting state.
func isWaitingForChainGate(err error) bool {
	return IsWaitingForMainChainForkActivation(err) || IsWaitingForGuardianNodeGroup(err)
}

// guardianNotReadyMarkers are the executor error texts for missing/empty guardian groups and
// non-member submitters (rgbx/executor checktx.go, lightclient/executor errors.go).
var guardianNotReadyMarkers = []string{
	"ErrGetGuardianNodeAddress",
	"ErrInvalidGuardianCommitter",
	"ErrGuardianNodeGroupUnavailable",
	"ErrIllegalCommitAddress",
	"invalid guardian committer",
	"get guardian node address error",
	"guardian node group not found",
	"guardian node group is empty",
}

// isGuardianNotReadyMessage reports whether an executor/chain error text means the guardian node
// group membership prerequisite is not met.
func isGuardianNotReadyMessage(msg string) bool {
	for _, marker := range guardianNotReadyMarkers {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// classifyGuardianNotReady wraps a matching chain error with the waiting sentinel.
func classifyGuardianNotReady(err error) error {
	if err == nil || IsWaitingForGuardianNodeGroup(err) {
		return err
	}
	if isGuardianNotReadyMessage(err.Error()) {
		return fmt.Errorf("%w: %v", ErrWaitingForGuardianNodeGroup, err)
	}
	return err
}

const (
	// guardianGateTTL bounds how often submitMainChainTx runs the membership pre-check. The
	// membership table changes rarely, and every submit path already calls submitMainChainTx.
	guardianGateTTL = 10 * time.Second
)

// requireGuardianMembershipReady is a best-effort pre-check before building/signing a tx: when
// the main chain reports an authoritative guardian title and membership list, wait locally if the
// group is missing/empty or the commit address is not a member. If the queries themselves are
// unavailable/unsupported, return nil and let the executor decide (the post-send error is still
// classified as ErrWaitingForGuardianNodeGroup), so a query limitation can never block a submit.
func (n *neutrinoClient) requireGuardianMembershipReady() error {
	if n == nil || n.mainChainGrpc == nil || strings.TrimSpace(n.commitAddr) == "" {
		return nil
	}
	n.guardianGateMu.Lock()
	if !n.guardianGateCheckedAt.IsZero() && time.Since(n.guardianGateCheckedAt) < guardianGateTTL {
		err := n.guardianGateErr
		n.guardianGateMu.Unlock()
		return err
	}
	n.guardianGateMu.Unlock()

	err := n.checkGuardianMembership()
	n.guardianGateMu.Lock()
	n.guardianGateCheckedAt = time.Now()
	n.guardianGateErr = err
	n.guardianGateMu.Unlock()
	return err
}

func (n *neutrinoClient) guardianQueryContext() (context.Context, context.CancelFunc) {
	parent := n.ctx
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, mainChainQueryTimeout)
}

func (n *neutrinoClient) queryGuardianTitle() (string, error) {
	ctx, cancel := n.guardianQueryContext()
	defer cancel()
	reply, err := n.mainChainGrpc.QueryChain(ctx, &types.ChainExecutor{
		Driver:   rtypes.RgbxX,
		FuncName: "GetGuardianParachainTitle",
		Param:    types.Encode(&types.ReqNil{}),
	})
	if err != nil {
		return "", err
	}
	if !reply.GetIsOk() {
		return "", fmt.Errorf("GetGuardianParachainTitle not ok: %s", strings.TrimSpace(string(reply.GetMsg())))
	}
	out := &types.ReplyString{}
	if err := types.Decode(reply.GetMsg(), out); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.GetData()), nil
}

func (n *neutrinoClient) queryGuardianAddrs(title string) (string, error) {
	ctx, cancel := n.guardianQueryContext()
	defer cancel()
	reply, err := n.mainChainGrpc.QueryChain(ctx, &types.ChainExecutor{
		Driver:   ptypes.ParaX,
		FuncName: "GetNodeGroupAddrs",
		Param:    types.Encode(&ptypes.ReqParacrossNodeInfo{Title: title}),
	})
	if err != nil {
		return "", err
	}
	if !reply.GetIsOk() {
		return "", fmt.Errorf("GetNodeGroupAddrs not ok: %s", strings.TrimSpace(string(reply.GetMsg())))
	}
	out := &types.ReplyConfig{}
	if err := types.Decode(reply.GetMsg(), out); err != nil {
		return "", err
	}
	return out.GetValue(), nil
}

func isGuardianGroupMissingErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "ErrTitleNotExist") ||
		strings.Contains(msg, "title not exist") ||
		strings.Contains(msg, "guardian node group not found")
}

func (n *neutrinoClient) checkGuardianMembership() error {
	title, err := n.queryGuardianTitle()
	if err != nil || title == "" {
		// The title query is best-effort; the executor remains authoritative.
		return nil
	}
	addrs, err := n.queryGuardianAddrs(title)
	if err != nil {
		if isGuardianGroupMissingErr(err) {
			return fmt.Errorf("%w: guardian node group %q is not available yet: %v",
				ErrWaitingForGuardianNodeGroup, title, err)
		}
		return nil
	}
	addrs = strings.TrimSpace(addrs)
	if addrs == "" {
		return fmt.Errorf("%w: guardian node group %q is empty", ErrWaitingForGuardianNodeGroup, title)
	}
	if !rtypes.IsGuardianAddress(addrs, strings.TrimSpace(n.commitAddr)) {
		return fmt.Errorf("%w: commit address %s is not a member of guardian node group %q",
			ErrWaitingForGuardianNodeGroup, n.commitAddr, title)
	}
	return nil
}
