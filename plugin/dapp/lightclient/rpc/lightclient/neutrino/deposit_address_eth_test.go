package neutrino

import (
	"bytes"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/stretchr/testify/require"

	rtypes "github.com/33cn/plugin/plugin/dapp/rgbx/types"
)

// Eth-format chain33 addresses (EIP-55 mixed-case and its all-lowercase spelling). The
// lowercase spelling is what tx.From() produces for an eth-signed transaction once
// ForkFormatAddressKey is active, so it is the chain-canonical userID.
const (
	testEthUserLower = "0x52908400098527886e0f7030069857d2e4169ee7"
	testEthUserMixed = "0x52908400098527886E0F7030069857D2E4169EE7"
)

// TestValidateDepositUserID_EthAddress pins how the bridge validates eth-format userIDs.
// The address string is also the P2WSH derivation label (raw bytes, case-sensitively), so
// the two spellings of the same account derive different scripts. The chain keys its
// registration by tx.From() (lowercase for eth-signed txs) and the deposit-request verifier
// requires the lowercase derived address, so the bridge accepts only the lowercase form and
// rejects EIP-55 mixed case instead of deriving a script the chain can never match.
func TestValidateDepositUserID_EthAddress(t *testing.T) {
	require.NoError(t, validateDepositUserID(testEthUserLower))
	require.Error(t, validateDepositUserID(testEthUserMixed))

	tssPub := newP2WSHTestTssPub(t).SerializeCompressed()

	lowerPk, err := rtypes.DeriveDepositPkScript(testEthUserLower, tssPub)
	require.NoError(t, err)
	mixedPk, err := rtypes.DeriveDepositPkScript(testEthUserMixed, tssPub)
	require.NoError(t, err)
	require.NotEqual(t, lowerPk, mixedPk, "derivation is case-sensitive: different spellings are different labels")

	// Deterministic for a fixed spelling.
	lowerPk2, err := rtypes.DeriveDepositPkScript(testEthUserLower, tssPub)
	require.NoError(t, err)
	require.True(t, bytes.Equal(lowerPk, lowerPk2))

	// RGB seal label fits in one canonical push for a 42-byte eth address.
	rgbPk, err := rtypes.DeriveRgbSealPkScript(testEthUserLower, tssPub)
	require.NoError(t, err)
	require.Len(t, rgbPk, 34)

	// Invalid addresses must still be rejected.
	for _, bad := range []string{
		"",
		"0x1234",
		"0x52908400098527886e0f7030069857d2e4169eeg",
		"0000000000000000000000000000000000000000000000000000000000000000:0",
		"not-a-chain33-address",
	} {
		require.Error(t, validateDepositUserID(bad), "bad userID %q", bad)
	}
}

// TestEnsureUserDepositScript_EthAddress checks the end-to-end bridge path for an eth-format
// userID: both the BTC deposit script and the RGB seal script derive, the deposit script is
// added to the watch set, and a repeated call is idempotent.
func TestEnsureUserDepositScript_EthAddress(t *testing.T) {
	pubKey := newP2WSHTestTssPub(t)
	b, _, _ := newTestWallet(t, pubKey, config{})
	b.notifyFn = func([]btcutil.Address) error { return nil }

	addr, err := b.ensureUserDepositScript(testEthUserLower)
	require.NoError(t, err)

	wantAddr, err := rtypes.DeriveDepositAddress(testEthUserLower, b.client.tss.tssPublicKey.SerializeCompressed(),
		&b.chainParams)
	require.NoError(t, err)
	require.Equal(t, wantAddr, addr)

	wantBtcPk, err := rtypes.DeriveDepositPkScript(testEthUserLower, b.client.tss.tssPublicKey.SerializeCompressed())
	require.NoError(t, err)
	wantRgbPk, err := rtypes.DeriveRgbSealPkScript(testEthUserLower, b.client.tss.tssPublicKey.SerializeCompressed())
	require.NoError(t, err)
	require.True(t, b.client.deposits.watchedScript(wantBtcPk))
	require.True(t, b.client.deposits.watchedScript(wantRgbPk))

	size := b.client.deposits.size()
	addr2, err := b.ensureUserDepositScript(testEthUserLower)
	require.NoError(t, err)
	require.Equal(t, addr, addr2)
	require.Equal(t, size, b.client.deposits.size(), "repeated request must not add scripts")

	// The mixed-case spelling is rejected outright, so it can never alias or add a second
	// script for the same account.
	_, err = b.ensureUserDepositScript(testEthUserMixed)
	require.Error(t, err)
	require.Equal(t, size, b.client.deposits.size())
}

func newP2WSHTestTssPub(t *testing.T) *btcec.PublicKey {
	t.Helper()
	vectors := loadDepositVectors(t)
	pub, err := btcec.ParsePubKey(vectorPub(t, vectors[0]))
	require.NoError(t, err)
	return pub
}
