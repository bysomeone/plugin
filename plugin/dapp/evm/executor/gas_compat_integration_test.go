// Copyright Fuzamei Corp. 2018 All Rights Reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package executor

// End-to-end coverage for the ForkEVMCompat gas model. Every case runs the same bytecode
// with the fork off (legacy Berlin table + no refunds) and on (EIP-2929/2200/3529/3860), and
// asserts the exact used-gas delta.

import (
	"math/big"
	"testing"

	"github.com/33cn/chain33/common/address"
	"github.com/33cn/chain33/system/address/btc"
	ctypes "github.com/33cn/chain33/types"
	vcomm "github.com/33cn/plugin/plugin/dapp/evm/executor/vm/common"
	"github.com/33cn/plugin/plugin/dapp/evm/executor/vm/params"
	"github.com/33cn/plugin/plugin/dapp/evm/executor/vm/runtime"
	evmtypes "github.com/33cn/plugin/plugin/dapp/evm/types"
	"github.com/stretchr/testify/require"
)

// PUSH1 0; SLOAD; POP; STOP
var (
	compatSloadOnceCode = []byte{0x60, 0x00, 0x54, 0x50, 0x00}
	// PUSH1 0; SLOAD; POP; PUSH1 0; SLOAD; POP; STOP
	compatSloadTwiceCode = []byte{0x60, 0x00, 0x54, 0x50, 0x60, 0x00, 0x54, 0x50, 0x00}
	// ADDRESS; BALANCE; POP; STOP
	compatBalanceSelfCode = []byte{0x30, 0x31, 0x50, 0x00}
	// PUSH1 0x99; BALANCE; POP; STOP
	compatBalanceColdCode = []byte{0x60, 0x99, 0x31, 0x50, 0x00}
	// PUSH1 1 (value); PUSH1 1 (key); SSTORE; STOP
	compatSstoreSetCode = []byte{0x60, 0x01, 0x60, 0x01, 0x55, 0x00}
	// PUSH1 0 (value); PUSH1 1 (key); SSTORE; STOP
	compatSstoreClearCode = []byte{0x60, 0x00, 0x60, 0x01, 0x55, 0x00}
	// PUSH1 0; PUSH1 1; SSTORE; PUSH1 0; PUSH1 2; SSTORE; STOP
	compatSstoreClearTwoCode = []byte{0x60, 0x00, 0x60, 0x01, 0x55, 0x60, 0x00, 0x60, 0x02, 0x55, 0x00}
)

func newCompatGasTestConfig(t *testing.T, enabled bool) *ctypes.Chain33Config {
	t.Helper()
	// Other tests replace the package-wide EVM address driver; restore the BTC one so the
	// tx envelope address keeps matching the EVM exec address.
	driver, err := address.LoadDriver(btc.NormalAddressID, -1)
	require.NoError(t, err)
	vcomm.InitEvmAddressDriver(driver)

	cfg := newTestConfig(t)
	if enabled {
		enableEVMCompat(cfg)
	} else {
		disableEVMCompat(cfg)
	}
	resetEvmExecAddress(cfg)
	return cfg
}

func receiptUsedGas(t *testing.T, receipt *ctypes.Receipt) uint64 {
	t.Helper()
	for _, log := range receipt.GetLogs() {
		if log.GetTy() != evmtypes.TyLogCallContract {
			continue
		}
		var contract evmtypes.ReceiptEVMContract
		require.NoError(t, ctypes.Decode(log.GetLog(), &contract))
		return contract.GetUsedGas()
	}
	t.Fatal("receipt has no TyLogCallContract log")
	return 0
}

// runCompatProgram deploys code, optionally seeds storage before the call, and returns the
// receipt's used gas under the given fork setting.
func runCompatProgram(t *testing.T, enabled bool, code []byte, seed map[uint64]uint64) uint64 {
	t.Helper()
	cfg := newCompatGasTestConfig(t, enabled)
	exec := newTestExecutor(t, cfg, 0)
	contractAddr := deployCode(t, cfg, exec, code)
	for key, value := range seed {
		keyHash := vcomm.BigToHash(new(big.Int).SetUint64(key))
		valueHash := vcomm.BigToHash(new(big.Int).SetUint64(value))
		exec.mStateDB.SetState(contractAddr, keyHash, valueHash)
	}
	receipt, err := exec.Exec(makeCallTx(cfg, roleLegitUser, contractAddr, nil, 0), 0)
	require.NoError(t, err)
	require.Equal(t, int32(ctypes.ExecOk), receipt.GetTy())
	return receiptUsedGas(t, receipt)
}

func TestEVMCompatGasSloadColdWarm(t *testing.T) {
	offOnce := runCompatProgram(t, false, compatSloadOnceCode, nil)
	onOnce := runCompatProgram(t, true, compatSloadOnceCode, nil)
	require.Equal(t, int64(params.ColdSloadCostEIP2929-params.SloadGasEIP150), int64(onOnce)-int64(offOnce),
		"a cold SLOAD costs 2100 instead of 200")
	// Absolute numbers: 21000 tx gas + PUSH1 (3) + SLOAD + POP (2).
	require.Equal(t, 21000+3+params.SloadGasEIP150+2, offOnce, "fork off keeps the legacy SLOAD price")
	require.Equal(t, 21000+3+params.ColdSloadCostEIP2929+2, onOnce, "fork on charges the EIP-2929 cold price")

	offTwice := runCompatProgram(t, false, compatSloadTwiceCode, nil)
	onTwice := runCompatProgram(t, true, compatSloadTwiceCode, nil)
	// The two-SLOAD program also adds PUSH1 (3) + POP (2) over the one-SLOAD program.
	const secondAccessOverhead = int64(params.WarmStorageReadCostEIP2929) + 3 + 2
	require.Equal(t, secondAccessOverhead, int64(onTwice)-int64(onOnce),
		"the second SLOAD of the same slot is warm (100)")
	require.Equal(t, int64(params.SloadGasEIP150)+3+2, int64(offTwice)-int64(offOnce),
		"fork off keeps 200 for both SLOADs")
}

func TestEVMCompatGasAccountAccess(t *testing.T) {
	// The contract itself is the tx target, so EIP-2929 warms it at tx start.
	offSelf := runCompatProgram(t, false, compatBalanceSelfCode, nil)
	onSelf := runCompatProgram(t, true, compatBalanceSelfCode, nil)
	require.Equal(t, int64(params.WarmStorageReadCostEIP2929)-int64(params.BalanceGasEIP150), int64(onSelf)-int64(offSelf),
		"BALANCE of the warm tx target costs 100 instead of 400")

	offCold := runCompatProgram(t, false, compatBalanceColdCode, nil)
	onCold := runCompatProgram(t, true, compatBalanceColdCode, nil)
	require.Equal(t, int64(params.ColdAccountAccessCostEIP2929-params.BalanceGasEIP150), int64(onCold)-int64(offCold),
		"BALANCE of a cold address costs 2600 instead of 400")
}

func TestEVMCompatGasSstore(t *testing.T) {
	offSet := runCompatProgram(t, false, compatSstoreSetCode, nil)
	onSet := runCompatProgram(t, true, compatSstoreSetCode, nil)
	require.Equal(t, int64(params.ColdSloadCostEIP2929), int64(onSet)-int64(offSet),
		"a cold zero-to-non-zero SSTORE adds the 2100 cold surcharge")
	require.Equal(t, 21000+3+3+params.SstoreSetGas, offSet, "fork off keeps the legacy SSTORE price")
	require.Equal(t, 21000+3+3+params.ColdSloadCostEIP2929+params.SstoreSetGasEIP2200, onSet,
		"fork on charges the EIP-2929 cold surcharge plus EIP-2200 net metering")

	// Clear a slot that was seeded before the call.
	offClear := runCompatProgram(t, false, compatSstoreClearCode, map[uint64]uint64{1: 1})
	onClear := runCompatProgram(t, true, compatSstoreClearCode, map[uint64]uint64{1: 1})
	require.Equal(t, int64(params.SstoreClearsScheduleRefundEIP3529), int64(offClear)-int64(onClear),
		"fork on applies the 4800 EIP-3529 clear refund; fork off ignores refunds")
	require.Equal(t, 21000+3+3+params.SstoreClearGas, offClear, "fork off ignores the refund entirely")
	require.Equal(t, 21000+3+3+params.SstoreClearGas-params.SstoreClearsScheduleRefundEIP3529, onClear,
		"fork on removes the 4800 refund from the used gas")

	// Two clears: the refund cap (gasUsed/5) binds and limits the applied refund.
	offTwo := runCompatProgram(t, false, compatSstoreClearTwoCode, map[uint64]uint64{1: 1, 2: 1})
	onTwo := runCompatProgram(t, true, compatSstoreClearTwoCode, map[uint64]uint64{1: 1, 2: 1})
	require.Equal(t, int64(offTwo/params.RefundQuotientEIP3529), int64(offTwo)-int64(onTwo),
		"the applied refund is capped at gasUsed/5")
}

func TestEVMCompatRefundCap(t *testing.T) {
	// applyEIP3529Refund is the single place the refund is applied (innerExec).
	require.Equal(t, uint64(800-160), applyEIP3529Refund(800, 4800), "refund above gasUsed/5 is capped")
	require.Equal(t, uint64(800-100), applyEIP3529Refund(800, 100), "refund below the cap is applied in full")
	require.Equal(t, uint64(800), applyEIP3529Refund(800, 0))
}

func makeDeployTxWithCode(cfg *ctypes.Chain33Config, code []byte) *ctypes.Transaction {
	execAddr := address.ExecAddress(cfg.ExecName(evmtypes.ExecutorName))
	action := &evmtypes.EVMContractAction{Code: code, ContractAddr: execAddr}
	tx := &ctypes.Transaction{
		ChainID: cfg.GetChainID(),
		Execer:  []byte(cfg.ExecName(evmtypes.ExecutorName)),
		Payload: ctypes.Encode(action),
		Fee:     1e6, To: execAddr, Nonce: 0,
	}
	signTx(tx, roleDeployer)
	return tx
}

// ForkEVMCompat is registered at MaxHeight: a chain that does not configure it keeps the
// legacy behaviour, the same as ForkEVMTransferRevert.
func TestEVMCompatForkOffByDefault(t *testing.T) {
	cfg := newTestConfig(t)
	require.Equal(t, int64(ctypes.MaxHeight), cfg.GetDappFork(evmtypes.ExecutorName, evmtypes.ForkEVMTransferRevert))
	require.Equal(t, int64(ctypes.MaxHeight), cfg.GetDappFork(evmtypes.ExecutorName, evmtypes.ForkEVMCompat))
	require.False(t, cfg.IsDappFork(0, evmtypes.ExecutorName, evmtypes.ForkEVMCompat))
}

// PUSH20 <beneficiary>; SELFDESTRUCT.
func selfdestructCode(beneficiary vcomm.Address) []byte {
	code := []byte{0x73} // PUSH20
	code = append(code, beneficiary.Bytes()...)
	return append(code, 0xff) // SELFDESTRUCT
}

func TestEVMCompatGasSelfdestruct(t *testing.T) {
	cfg := newCompatGasTestConfig(t, true)
	// The sender is warmed at transaction start (EIP-2929), so it is the warm beneficiary.
	sender := vcomm.StringToAddress(addrFromRole(cfg, roleLegitUser))
	require.NotNil(t, sender)
	cold := vcomm.BytesToAddress([]byte{0x99})
	require.NotEqual(t, *sender, cold)

	coldCode := selfdestructCode(cold)
	offCold := runCompatProgram(t, false, coldCode, nil)
	onCold := runCompatProgram(t, true, coldCode, nil)
	require.Equal(t, params.TxGas+3, offCold, "fork off: PUSH20 only, SELFDESTRUCT has no base cost")

	warmCode := selfdestructCode(*sender)
	offWarm := runCompatProgram(t, false, warmCode, nil)
	onWarm := runCompatProgram(t, true, warmCode, nil)
	require.Equal(t, params.TxGas+3, offWarm)

	require.Equal(t, params.TxGas+3+params.SelfdestructGasEIP150+params.ColdAccountAccessCostEIP2929, onCold,
		"fork on charges the 5000 base and the 2600 cold beneficiary surcharge")
	require.Equal(t, params.TxGas+3+params.SelfdestructGasEIP150, onWarm,
		"a warm beneficiary adds no surcharge")
	require.Equal(t, params.ColdAccountAccessCostEIP2929, onCold-onWarm,
		"the cold-warm difference is 2600")
}

func TestEVMCompatGasSelfdestructBeneficiaryCreation(t *testing.T) {
	const fundedBalance = 1000

	used := func(funded bool) uint64 {
		cfg := newCompatGasTestConfig(t, true)
		exec := newTestExecutor(t, cfg, 0)
		beneficiary := vcomm.BytesToAddress([]byte{0x99})
		contractAddr := deployCode(t, cfg, exec, selfdestructCode(beneficiary))
		if funded {
			fundAddr(t, exec, contractAddr, fundedBalance)
		}
		receipt, err := exec.Exec(makeCallTx(cfg, roleLegitUser, contractAddr, nil, 0), 0)
		require.NoError(t, err)
		require.Equal(t, int32(ctypes.ExecOk), receipt.GetTy())
		return receiptUsedGas(t, receipt)
	}

	// 21000 tx + 3 PUSH20 + 5000 SELFDESTRUCT base + 2600 cold, empty beneficiary.
	require.Equal(t, uint64(28603), used(false))
	// The funded contract pays an empty beneficiary, so the payout creates it: +25000.
	require.Equal(t, uint64(53603), used(true))
}

func TestEVMCompatEIP3860CreationTransaction(t *testing.T) {
	// Over-limit initcode: rejected only with the fork on.
	tooLarge := make([]byte, params.MaxInitCodeSize+1)
	for _, enabled := range []bool{false, true} {
		cfg := newCompatGasTestConfig(t, enabled)
		exec := newTestExecutor(t, cfg, 0)
		tx := makeDeployTxWithCode(cfg, tooLarge)
		receipt, err := exec.Exec(tx, 0)
		if enabled {
			require.ErrorIs(t, err, runtime.ErrMaxInitCodeSizeExceeded)
			require.Nil(t, receipt)
		} else {
			require.NoError(t, err)
			require.Equal(t, int32(ctypes.ExecOk), receipt.GetTy(), "fork off keeps executing large initcode")
		}
	}

	// 2 gas per 32-byte word of initcode: the same deployment costs the word gas more.
	initcode := wrapInit([]byte{0x00})
	wordGas := params.InitCodeWordGas * ((uint64(len(initcode)) + 31) / 32)

	used := func(enabled bool) uint64 {
		cfg := newCompatGasTestConfig(t, enabled)
		exec := newTestExecutor(t, cfg, 0)
		tx := makeDeployTxWithCode(cfg, initcode)
		receipt, err := exec.Exec(tx, 0)
		require.NoError(t, err)
		require.Equal(t, int32(ctypes.ExecOk), receipt.GetTy())
		return receiptUsedGas(t, receipt)
	}
	require.Equal(t, int64(wordGas), int64(used(true))-int64(used(false)),
		"creation transactions charge InitCodeWordGas per 32-byte word")
}

// EIP-3860 on creation transactions is gated by ForkEVMCompat, not by ForkIntrinsicGas:
// a chain that enables only the compatibility fork must still reject oversized initcode
// and pay the per-word charge.
func TestEVMCompatEIP3860WithoutIntrinsicGas(t *testing.T) {
	newCfg := func(compat bool) *ctypes.Chain33Config {
		cfg := newCompatGasTestConfig(t, compat)
		cfg.SetDappFork(evmtypes.ExecutorName, evmtypes.ForkIntrinsicGas, ctypes.MaxHeight)
		require.False(t, cfg.IsDappFork(0, evmtypes.ExecutorName, evmtypes.ForkIntrinsicGas))
		return cfg
	}

	initcode := wrapInit([]byte{0x00})
	wordGas := params.InitCodeWordGas * ((uint64(len(initcode)) + 31) / 32)
	used := func(compat bool) uint64 {
		cfg := newCfg(compat)
		exec := newTestExecutor(t, cfg, 0)
		receipt, err := exec.Exec(makeDeployTxWithCode(cfg, initcode), 0)
		require.NoError(t, err)
		require.Equal(t, int32(ctypes.ExecOk), receipt.GetTy())
		return receiptUsedGas(t, receipt)
	}
	require.Equal(t, int64(wordGas), int64(used(true))-int64(used(false)),
		"the per-word charge still applies with ForkIntrinsicGas off")

	cfg := newCfg(true)
	exec := newTestExecutor(t, cfg, 0)
	tooLarge := make([]byte, params.MaxInitCodeSize+1)
	receipt, err := exec.Exec(makeDeployTxWithCode(cfg, tooLarge), 0)
	require.ErrorIs(t, err, runtime.ErrMaxInitCodeSizeExceeded)
	require.Nil(t, receipt)
}
