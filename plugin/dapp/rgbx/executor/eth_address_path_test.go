package executor

import (
	"strings"
	"testing"

	"github.com/33cn/chain33/client/mocks"
	"github.com/33cn/chain33/common/address"
	"github.com/33cn/chain33/common/crypto"
	_ "github.com/33cn/chain33/system/address/eth"
	"github.com/33cn/chain33/types"
	"github.com/33cn/chain33/util"
	ltypes "github.com/33cn/plugin/plugin/dapp/lightclient/lighttypes"
	rtypes "github.com/33cn/plugin/plugin/dapp/rgbx/types"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// ethSignType is the signature type of an eth-format chain33 transaction
// (secp256k1eth crypto driver + eth address driver), so tx.From() derives an 0x address.
var ethSignType = types.EncodeSignID(types.SECP256K1ETH, types.EthAddressID)

func deriveEthAddress(t *testing.T, priv crypto.PrivKey) string {
	t.Helper()
	pub, err := btcec.ParsePubKey(priv.PubKey().Bytes())
	require.NoError(t, err)
	// Match secp256k1eth's uncompressed public key so the eth driver derives the same
	// address a real eth-signed transaction would carry.
	addr := address.PubKeyToAddr(2, pub.SerializeUncompressed())
	require.True(t, address.IsEthAddress(addr))
	require.Equal(t, strings.ToLower(addr), addr, "chain33 canonical eth address is lowercase")
	return addr
}

func signEthTx(t *testing.T, tx *types.Transaction, priv crypto.PrivKey) string {
	t.Helper()
	tx.Sign(ethSignType, priv)
	require.NotNil(t, tx.Signature)
	from := tx.From()
	require.True(t, address.IsEthAddress(from), "tx.From() must be eth format, got %q", from)
	require.Equal(t, strings.ToLower(from), from)
	return from
}

// TestEthFormatAddress_DepositTransferWithdraw exercises the full BTC-deposit → XBTC
// transfer → XBTC withdrawal path for a user whose chain33 account uses the eth address
// format (0x...). Every transaction is signed with the eth signature type, so tx.From()
// is the eth-format address.
func TestEthFormatAddress_DepositTransferWithdraw(t *testing.T) {
	r := newRgbx()
	dir, state, local := util.CreateTestDB()
	defer util.CloseTestDB(dir, state)

	api := &mocks.QueueProtocolAPI{}
	api.On("GetConfig").Return(testCfg)
	api.On("Query", ltypes.LightclientX, "GetBtcNetName", mock.Anything).Return(&types.ReplyString{Data: "testnet3"}, nil)
	r.SetAPI(api)
	r.SetStateDB(state)
	r.SetLocalDB(local)
	setBtcNetNameForTest(t, state, "testnet3")
	setCrossChainInfoForTest(t, state, "btc", rtypes.CrossChainAssetBtc, rtypes.BTCChainPrecision,
		newP2WSHDepositFixture(t, frozenVectorA).tssPub)

	_, ethPriv := util.Genaddress()
	ethAddr := deriveEthAddress(t, ethPriv)

	// Register the user's BTC deposit script through the real executor action.
	regTx, err := r.GetExecutorType().CreateTransaction(rtypes.NameRegisterDepositScriptAction,
		&rtypes.RegisterDepositScript{})
	require.NoError(t, err)
	require.Equal(t, ethAddr, signEthTx(t, regTx, ethPriv))
	require.NoError(t, r.CheckTx(regTx, 0))
	regReceipt, err := r.Exec(regTx, 0)
	require.NoError(t, err)
	applyStateKV(t, state, regReceipt.KV)

	// Query normalization: an EIP-55 / upper-case spelling of the same eth address resolves
	// the canonical (lowercase) registration through both deposit-address queries.
	regAddrMixed := "0x" + strings.ToUpper(ethAddr[2:])
	byAddr, err := r.(*rgbx).Query_GetDepositAddress(&types.ReqString{Data: regAddrMixed})
	require.NoError(t, err)
	require.Equal(t, ethAddr, byAddr.GetUserID())
	require.NotEmpty(t, byAddr.GetAddress())
	byGen, err := r.(*rgbx).Query_GetDepositAddressByGeneration(
		&rtypes.ReqDepositAddressGeneration{UserID: regAddrMixed, Generation: byAddr.GetGeneration()})
	require.NoError(t, err)
	require.Equal(t, byAddr.GetAddress(), byGen.GetAddress())
	// The same key canonicalization applies to the deposit dedup key and pending-by-from key.
	require.Equal(t, formatDepositScriptKey(ethAddr), formatDepositScriptKey(regAddrMixed))
	require.Equal(t, formatDepositUsedTxIDKey([]byte("tx"), ethAddr, 1),
		formatDepositUsedTxIDKey([]byte("tx"), regAddrMixed, 1))
	require.Equal(t, formatPendingTxFromKey(ethAddr), formatPendingTxFromKey(regAddrMixed))
	// checkRegisterDepositScript accepts either spelling and normalizes to the same key.
	require.NoError(t, r.(*rgbx).checkRegisterDepositScript("tx-reg-mixed", regAddrMixed))

	// Deposit: the BTC tx proof pays the P2WSH script derived from the eth userID.
	deposit := &rtypes.DepositAsset{
		Amount:         1000,
		DepositAddress: ethAddr,
		AssetSymbol:    "btc",
	}
	installValidDepositProof(t, r.(*rgbx), state, deposit, "eth-format-deposit", false)
	depositTx, err := r.GetExecutorType().CreateTransaction(rtypes.NameDepositAssetAction, deposit)
	require.NoError(t, err)
	signEthTx(t, depositTx, ethPriv)
	require.NoError(t, r.CheckTx(depositTx, 0))
	depositReceipt, err := r.Exec(depositTx, 0)
	require.NoError(t, err)
	applyStateKV(t, state, depositReceipt.KV)
	depositLocal, err := r.ExecLocal(depositTx, &types.ReceiptData{Ty: depositReceipt.Ty, Logs: depositReceipt.Logs}, 0)
	require.NoError(t, err)
	applyLocalKV(t, local, depositLocal.KV)

	accDB, err := r.(*rgbx).newAccount(formatCrossChainSymbol("btc"))
	require.NoError(t, err)
	require.Equal(t, int64(1000), accDB.LoadAccount(ethAddr).GetBalance())

	// Account key normalization: an EIP-55 / upper-case spelling of the same eth address
	// resolves the same account entry (FormatAddrKey lowercases eth addresses).
	mixedEthAddr := "0x" + strings.ToUpper(ethAddr[2:])
	require.True(t, address.IsEthAddress(mixedEthAddr))
	require.NotEqual(t, ethAddr, mixedEthAddr)
	require.Equal(t, int64(1000), accDB.LoadAccount(mixedEthAddr).GetBalance())

	// Transfer XBTC to another eth-format account.
	_, eth2Priv := util.Genaddress()
	eth2Addr := deriveEthAddress(t, eth2Priv)
	transfer := &rtypes.TransferAsset{
		Amount: 100,
		Symbol: formatCrossChainSymbol("btc"),
		To:     eth2Addr,
	}
	transferTx, err := r.GetExecutorType().CreateTransaction(rtypes.NameTransferAction, transfer)
	require.NoError(t, err)
	require.Equal(t, ethAddr, signEthTx(t, transferTx, ethPriv))
	require.NoError(t, r.CheckTx(transferTx, 0))
	transferReceipt, err := r.Exec(transferTx, 1)
	require.NoError(t, err)
	applyStateKV(t, state, transferReceipt.KV)
	require.Equal(t, int64(900), accDB.LoadAccount(ethAddr).GetBalance())
	require.Equal(t, int64(100), accDB.LoadAccount(eth2Addr).GetBalance())

	// Withdraw from the eth-format account to a BTC witness destination.
	destAddr, _ := newTestnetWitnessAddr(t)
	withdraw := &rtypes.WithdrawAsset{
		Amount:          600,
		FeeRate:         10,
		DestinationAddr: destAddr,
		AssetSymbol:     "BTC",
	}
	withdrawTx, err := r.GetExecutorType().CreateTransaction(rtypes.NameWithdrawAssetAction, withdraw)
	require.NoError(t, err)
	require.Equal(t, ethAddr, signEthTx(t, withdrawTx, ethPriv))
	require.NoError(t, r.CheckTx(withdrawTx, 0))
	withdrawReceipt, err := r.Exec(withdrawTx, 2)
	require.NoError(t, err)
	applyStateKV(t, state, withdrawReceipt.KV)
	withdrawLocal, err := r.ExecLocal(withdrawTx, &types.ReceiptData{Ty: withdrawReceipt.Ty, Logs: withdrawReceipt.Logs}, 2)
	require.NoError(t, err)
	applyLocalKV(t, local, withdrawLocal.KV)

	listResp, err := r.(*rgbx).Query_ListPendingTxByFrom(&types.ReqString{Data: ethAddr})
	require.NoError(t, err)
	require.Len(t, listResp.(*rtypes.PendingTxs).GetPendingList(), 1)

	require.Equal(t, int64(300), accDB.LoadAccount(ethAddr).GetBalance())
	lockAddr := r.(*rgbx).crossChainLockAddress(accDB)
	require.Equal(t, int64(600), accDB.LoadAccount(lockAddr).GetBalance())

	// Confirm settlement releases the lock; the balance stays with the eth account.
	confirm := &rtypes.ConfirmTx{
		ActionType:           rtypes.TyWithdrawAsset,
		TxBlockHeight:        0,
		TxIndex:              2,
		TxHash:               withdrawTx.Hash(),
		ConfirmedBlockHeight: 3,
	}
	confirmTx, err := r.GetExecutorType().CreateTransaction(rtypes.NameConfirmAction, confirm)
	require.NoError(t, err)
	confirmTx.Sign(types.SECP256K1, testPriv)
	confirmReceipt, err := r.Exec(confirmTx, 3)
	require.NoError(t, err)
	applyStateKV(t, state, confirmReceipt.KV)
	confirmLocal, err := r.ExecLocal(confirmTx, &types.ReceiptData{Ty: confirmReceipt.Ty, Logs: confirmReceipt.Logs}, 3)
	require.NoError(t, err)
	applyLocalKV(t, local, confirmLocal.KV)

	require.Equal(t, int64(300), accDB.LoadAccount(ethAddr).GetBalance())
	require.Equal(t, int64(0), accDB.LoadAccount(lockAddr).GetBalance())
	listResp, err = r.(*rgbx).Query_ListPendingTxByFrom(&types.ReqString{Data: ethAddr})
	require.NoError(t, err)
	require.Len(t, listResp.(*rtypes.PendingTxs).GetPendingList(), 0)
}

// TestEthFormatAddress_InvalidAndCaseMismatchRejected covers the negative side:
// malformed addresses are still rejected, and a mixed-case spelling of a registered eth
// userID does not match the (lowercase) chain registration.
func TestEthFormatAddress_InvalidAndCaseMismatchRejected(t *testing.T) {
	r := newRgbx()
	dir, state, _ := util.CreateTestDB()
	defer util.CloseTestDB(dir, state)

	api := &mocks.QueueProtocolAPI{}
	api.On("GetConfig").Return(testCfg)
	r.SetAPI(api)
	r.SetStateDB(state)
	setBtcNetNameForTest(t, state, "testnet3")
	setCrossChainInfoForTest(t, state, "btc", rtypes.CrossChainAssetBtc, rtypes.BTCChainPrecision,
		newP2WSHDepositFixture(t, frozenVectorA).tssPub)

	_, ethPriv := util.Genaddress()
	ethAddr := deriveEthAddress(t, ethPriv)
	setDepositScriptRegisteredForTest(t, r.(*rgbx), state, ethAddr)

	validDeposit := &rtypes.DepositAsset{
		Amount:         1000,
		DepositAddress: ethAddr,
		AssetSymbol:    "btc",
	}
	installValidDepositProof(t, r.(*rgbx), state, validDeposit, "eth-format-invalid", false)

	// Malformed eth address: rejected before any proof/registration lookup.
	bad := &rtypes.DepositAsset{
		Amount:         10,
		DepositAddress: "0x1234",
		AssetSymbol:    "btc",
		TxProof:        validDeposit.GetTxProof(),
	}
	require.ErrorIs(t, r.(*rgbx).checkDeposit("tx-bad-eth", bad), ErrInvalidDepositAddress)

	// Mixed-case spelling of the same account is not the canonical derivation label (derivation
	// is case-sensitive), so the claim fails closed before any lookup instead of minting to a
	// mismatched script.
	mixed := &rtypes.DepositAsset{
		Amount:         10,
		DepositAddress: "0x" + strings.ToUpper(ethAddr[2:]),
		AssetSymbol:    "btc",
		TxProof:        validDeposit.GetTxProof(),
	}
	require.ErrorIs(t, r.(*rgbx).checkDeposit("tx-mixed-eth", mixed), ErrInvalidDepositAddress)
}
