package neutrino

import (
	"errors"
	"strings"
	"time"

	"github.com/33cn/chain33/system/crypto/tss"
	"github.com/33cn/plugin/plugin/dapp/lightclient/rpc/lightclient/neutrino/rgb20"
	rtypes "github.com/33cn/plugin/plugin/dapp/rgbx/types"
)

func (t *tssService) allowLog(key string, interval time.Duration) bool {
	if t == nil || t.client == nil {
		return true
	}
	return t.client.allowLog(key, interval)
}

// missingConfiguredPeers returns configured TSS peers not currently connected. Unit-test
// services without a queue client skip the pre-check.
func (t *tssService) missingConfiguredPeers() ([]string, error) {
	if t == nil || t.client == nil || t.client.qclient == nil || len(t.cfg.Peers) == 0 {
		return nil, nil
	}
	connected, err := tss.FetchConnectedPeers(t.client.qclient, 3*time.Second)
	if err != nil {
		return nil, err
	}
	have := make(map[string]bool, len(connected))
	for _, peer := range connected {
		if peer != nil {
			have[peer.Name] = true
		}
	}
	var missing []string
	for _, peer := range t.cfg.Peers {
		if !have[peer] {
			missing = append(missing, peer)
		}
	}
	return missing, nil
}

// waitForConfiguredPeers blocks until every configured TSS peer is connected (or the context
// ends). CGGMP DKG/refresh require all configured participants; running them early only burns a
// full timeout and logs ERROR every retry. Waiting logs are rate-limited.
func (t *tssService) waitForConfiguredPeers(phase string) bool {
	if t == nil || t.client == nil || t.client.qclient == nil || len(t.cfg.Peers) == 0 {
		return true
	}
	for {
		if t.client.ctx != nil && t.client.ctx.Err() != nil {
			return false
		}
		missing, err := t.missingConfiguredPeers()
		if err == nil && len(missing) == 0 {
			return true
		}
		if t.allowLog("tss-peers:"+phase, 30*time.Second) {
			if err != nil {
				log.Info("waiting for tss peer connectivity before starting protocol",
					"phase", phase, "err", err)
			} else {
				log.Info("waiting for tss peers to connect before starting protocol",
					"phase", phase, "missing", missing)
			}
		}
		if t.client.ctx == nil {
			time.Sleep(3 * time.Second)
			continue
		}
		select {
		case <-t.client.ctx.Done():
			return false
		case <-time.After(3 * time.Second):
		}
	}
}

// isTssTransientWaiting reports whether a sign-notify handler failure is a known waiting state
// (sidecar unavailable, guardian/fork/depth wait, sidecar sync, DKG not completed) rather than a
// genuine error. Callers log these at Debug (rate-limited) instead of ERROR.
func isTssTransientWaiting(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, rtypes.ErrWaitingForMainChainForkActivation) ||
		IsWaitingForGuardianNodeGroup(err) ||
		IsWaitingForBtcDepositDepth(err) ||
		IsWaitingForBtcConfirmDepth(err) ||
		rgb20.IsWaitingForSidecarSync(err) {
		return true
	}
	msg := err.Error()
	for _, marker := range []string{
		"sidecar unavailable",
		"sidecar not started",
		"sidecar not connected",
		"DKG not completed",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// tssWaitLogCategory maps a waiting error to a bounded log-rate-limit category instead of using
// the full error text (which may contain varying values such as heights/paths).
func tssWaitLogCategory(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, rtypes.ErrWaitingForMainChainForkActivation):
		return "fork-wait"
	case IsWaitingForGuardianNodeGroup(err):
		return "guardian-wait"
	case IsWaitingForBtcDepositDepth(err):
		return "deposit-depth"
	case IsWaitingForBtcConfirmDepth(err):
		return "confirm-depth"
	case rgb20.IsWaitingForSidecarSync(err):
		return "sidecar-sync"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "sidecar unavailable"):
		return "sidecar-unavailable"
	case strings.Contains(msg, "sidecar not started"):
		return "sidecar-not-started"
	case strings.Contains(msg, "sidecar not connected"):
		return "sidecar-not-connected"
	case strings.Contains(msg, "DKG not completed"):
		return "dkg-pending"
	default:
		return "other"
	}
}
