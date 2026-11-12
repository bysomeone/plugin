// Copyright Fuzamei Corp. 2018 All Rights Reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime

// Unit coverage for the ForkEVMCompat gas model: EIP-2929 cold/warm access, EIP-2200 net
// SSTORE metering, EIP-3529 refunds and EIP-3860 initcode metering. Fork-off selection (the
// legacy Berlin table) and the tx-start warm set are covered here too.

import (
	"math"
	"math/big"
	"strings"
	"testing"

	"github.com/33cn/chain33/common/address"
	ctypes "github.com/33cn/chain33/types"
	vmcommon "github.com/33cn/plugin/plugin/dapp/evm/executor/vm/common"
	"github.com/33cn/plugin/plugin/dapp/evm/executor/vm/params"
	evmtypes "github.com/33cn/plugin/plugin/dapp/evm/types"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func newCompatGasEnv(t *testing.T, enabled bool) *gapEnv {
	t.Helper()
	cfgStr := strings.Replace(ctypes.GetDefaultCfgstring(), `Title="local"`, `Title="compat-gas"`, 1)
	cfg := ctypes.NewChain33Config(cfgStr)
	height := int64(0)
	if !enabled {
		height = ctypes.MaxHeight
	}
	cfg.SetDappFork(evmtypes.ExecutorName, evmtypes.ForkEVMCompat, height)
	require.Equal(t, enabled, cfg.IsDappFork(1, evmtypes.ExecutorName, evmtypes.ForkEVMCompat))
	return newGapEnvWithCfg(t, cfg, "compat-gas")
}

func newGasStack(values ...uint64) *Stack {
	stack := newstack()
	for _, v := range values {
		stack.push(uint256.NewInt(v))
	}
	return stack
}

func newGasContract(self vmcommon.Address, gas uint64) *Contract {
	return NewContract(AccountRef(addr(0x01)), AccountRef(self), big.NewInt(0), gas)
}

func TestEVMCompatInstructionSetSelection(t *testing.T) {
	on := newCompatGasEnv(t, true)
	require.NotNil(t, on.evm.Interpreter.cfg.JumpTable[PUSH0], "ForkEVMCompat must add PUSH0")
	require.NotNil(t, on.evm.Interpreter.cfg.JumpTable[BASEFEE])
	require.NotNil(t, on.evm.Interpreter.cfg.JumpTable[MCOPY])
	require.NotNil(t, on.evm.Interpreter.cfg.JumpTable[TLOAD])
	require.NotNil(t, on.evm.Interpreter.cfg.JumpTable[TSTORE])

	off := newCompatGasEnv(t, false)
	require.Nil(t, off.evm.Interpreter.cfg.JumpTable[PUSH0], "fork off must keep PUSH0 invalid")
	require.Nil(t, off.evm.Interpreter.cfg.JumpTable[BASEFEE])
	require.Nil(t, off.evm.Interpreter.cfg.JumpTable[MCOPY])
	require.Nil(t, off.evm.Interpreter.cfg.JumpTable[TLOAD])
	require.Nil(t, off.evm.Interpreter.cfg.JumpTable[TSTORE])
	// Gas wiring is the legacy Berlin table as well.
	require.Equal(t, params.SloadGasEIP150, off.evm.Interpreter.cfg.JumpTable[SLOAD].constantGas)
}

func TestEVMCompatSloadColdWarm(t *testing.T) {
	env := newCompatGasEnv(t, true)
	contractAddr := addr(0x10)
	contract := newGasContract(contractAddr, 1_000_000)
	stack := newGasStack(0) // key
	defer returnStack(stack)

	gas, err := gasSLoadEIP2929(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Equal(t, params.ColdSloadCostEIP2929, gas, "first SLOAD of a slot is cold")

	gas, err = gasSLoadEIP2929(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Equal(t, params.WarmStorageReadCostEIP2929, gas, "second SLOAD of the same slot is warm")
	require.True(t, env.mdb.AddressInAccessList(contractAddr.String()), "slot access warms the address")
}

func TestEVMCompatAccountAccessColdWarm(t *testing.T) {
	env := newCompatGasEnv(t, true)
	stack := newGasStack(0)
	defer returnStack(stack)

	gas, err := gasEIP2929AccountCheck(env.evm, newGasContract(addr(0x11), 100_000), stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Equal(t, params.ColdAccountAccessCostEIP2929-params.WarmStorageReadCostEIP2929, gas)

	gas, err = gasEIP2929AccountCheck(env.evm, newGasContract(addr(0x11), 100_000), stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Zero(t, gas)
}

func TestEVMCompatExtCodeCopyColdWarm(t *testing.T) {
	env := newCompatGasEnv(t, true)
	// Stack: length (deepest), code offset, memory offset, address (top).
	stack := newGasStack(0, 0, 0, 0)
	defer returnStack(stack)
	contract := newGasContract(addr(0x13), 100_000)

	gas, err := gasExtCodeCopyEIP2929(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Equal(t, params.ColdAccountAccessCostEIP2929-params.WarmStorageReadCostEIP2929, gas)

	gas, err = gasExtCodeCopyEIP2929(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Zero(t, gas)
}

func TestEVMCompatCallVariantColdSurcharge(t *testing.T) {
	env := newCompatGasEnv(t, true)
	stack := newGasStack(0, 50_000) // value at depth 1; gas requested on top
	defer returnStack(stack)
	contract := newGasContract(addr(0x12), 100_000)

	called := false
	old := func(evm *EVM, c *Contract, s *Stack, mem *Memory, size uint64) (uint64, error) {
		called = true
		return 1_000, nil
	}
	wrapped := makeCallVariantGasCallEIP2929(old)

	gas, err := wrapped(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.True(t, called)
	require.Equal(t, 1_000+params.ColdAccountAccessCostEIP2929-params.WarmStorageReadCostEIP2929, gas)
	require.Equal(t, uint64(100_000), contract.Gas, "the temporary cold deduction is added back")

	gas, err = wrapped(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Equal(t, uint64(1_000), gas, "warm target adds nothing")
}

func seedSlot(t *testing.T, env *gapEnv, contractAddr vmcommon.Address, key, value uint64) {
	t.Helper()
	env.deploy(contractAddr, addr(0x01), []byte{0x00})
	env.mdb.SetState(contractAddr.String(), vmcommon.BytesToHash(uint256.NewInt(key).Bytes()), vmcommon.BytesToHash(uint256.NewInt(value).Bytes()))
}

func TestEVMCompatSstoreNetMetering(t *testing.T) {
	const clearingRefund = params.SstoreClearsScheduleRefundEIP3529
	key := uint64(1)

	t.Run("cold clean zero to non-zero", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		contractAddr := addr(0x20)
		seedSlot(t, env, contractAddr, key, 0)
		stack := newGasStack(7, key) // key on top, value below
		defer returnStack(stack)

		gas, err := gasSStoreEIP3529(env.evm, newGasContract(contractAddr, 100_000), stack, NewMemory(), 0)
		require.NoError(t, err)
		require.Equal(t, params.ColdSloadCostEIP2929+params.SstoreSetGasEIP2200, gas)
		require.Zero(t, env.mdb.GetRefund())
	})
	t.Run("cold clean non-zero reset", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		contractAddr := addr(0x21)
		seedSlot(t, env, contractAddr, key, 5)
		stack := newGasStack(7, key)
		defer returnStack(stack)

		gas, err := gasSStoreEIP3529(env.evm, newGasContract(contractAddr, 100_000), stack, NewMemory(), 0)
		require.NoError(t, err)
		require.Equal(t, params.ColdSloadCostEIP2929+(params.SstoreResetGasEIP2200-params.ColdSloadCostEIP2929), gas)
	})
	t.Run("cold clear adds EIP-3529 refund", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		contractAddr := addr(0x22)
		seedSlot(t, env, contractAddr, key, 5)
		stack := newGasStack(0, key)
		defer returnStack(stack)

		gas, err := gasSStoreEIP3529(env.evm, newGasContract(contractAddr, 100_000), stack, NewMemory(), 0)
		require.NoError(t, err)
		require.Equal(t, params.ColdSloadCostEIP2929+(params.SstoreResetGasEIP2200-params.ColdSloadCostEIP2929), gas)
		require.Equal(t, clearingRefund, env.mdb.GetRefund())
	})
	t.Run("warm noop", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		contractAddr := addr(0x23)
		seedSlot(t, env, contractAddr, key, 5)
		contract := newGasContract(contractAddr, 100_000)
		stack := newGasStack(5, key)
		defer returnStack(stack)

		// Warm the slot first.
		_, err := gasSLoadEIP2929(env.evm, contract, newGasStack(key), NewMemory(), 0)
		require.NoError(t, err)
		gas, err := gasSStoreEIP3529(env.evm, contract, stack, NewMemory(), 0)
		require.NoError(t, err)
		require.Equal(t, params.WarmStorageReadCostEIP2929, gas)
	})
	t.Run("dirty recreate subtracts the clear refund", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		contractAddr := addr(0x24)
		seedSlot(t, env, contractAddr, key, 5)
		contract := newGasContract(contractAddr, 100_000)
		cHash := vmcommon.BytesToHash(uint256.NewInt(key).Bytes())

		clearStack := newGasStack(0, key)
		_, err := gasSStoreEIP3529(env.evm, contract, clearStack, NewMemory(), 0)
		require.NoError(t, err)
		require.Equal(t, clearingRefund, env.mdb.GetRefund())
		env.mdb.SetState(contractAddr.String(), cHash, vmcommon.Hash{})

		recreateStack := newGasStack(9, key)
		gas, err := gasSStoreEIP3529(env.evm, contract, recreateStack, NewMemory(), 0)
		require.NoError(t, err)
		require.Equal(t, params.WarmStorageReadCostEIP2929, gas)
		require.Zero(t, env.mdb.GetRefund(), "recreating the cleared slot removes the refund")

		returnStack(clearStack)
		returnStack(recreateStack)
	})
	t.Run("dirty reset to original zero refunds set minus sload", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		contractAddr := addr(0x25)
		seedSlot(t, env, contractAddr, key, 0)
		contract := newGasContract(contractAddr, 100_000)
		cHash := vmcommon.BytesToHash(uint256.NewInt(key).Bytes())

		setStack := newGasStack(3, key)
		_, err := gasSStoreEIP3529(env.evm, contract, setStack, NewMemory(), 0)
		require.NoError(t, err)
		env.mdb.SetState(contractAddr.String(), cHash, vmcommon.BytesToHash(uint256.NewInt(3).Bytes()))

		resetStack := newGasStack(0, key)
		gas, err := gasSStoreEIP3529(env.evm, contract, resetStack, NewMemory(), 0)
		require.NoError(t, err)
		require.Equal(t, params.WarmStorageReadCostEIP2929, gas)
		require.Equal(t, params.SstoreSetGasEIP2200-params.WarmStorageReadCostEIP2929, env.mdb.GetRefund())

		returnStack(setStack)
		returnStack(resetStack)
	})
	t.Run("dirty reset to original non-zero refunds reset minus sload", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		contractAddr := addr(0x26)
		seedSlot(t, env, contractAddr, key, 5)
		contract := newGasContract(contractAddr, 100_000)
		cHash := vmcommon.BytesToHash(uint256.NewInt(key).Bytes())

		setStack := newGasStack(7, key)
		_, err := gasSStoreEIP3529(env.evm, contract, setStack, NewMemory(), 0)
		require.NoError(t, err)
		env.mdb.SetState(contractAddr.String(), cHash, vmcommon.BytesToHash(uint256.NewInt(7).Bytes()))

		resetStack := newGasStack(5, key)
		gas, err := gasSStoreEIP3529(env.evm, contract, resetStack, NewMemory(), 0)
		require.NoError(t, err)
		require.Equal(t, params.WarmStorageReadCostEIP2929, gas)
		require.Equal(t, (params.SstoreResetGasEIP2200-params.ColdSloadCostEIP2929)-params.WarmStorageReadCostEIP2929, env.mdb.GetRefund())

		returnStack(setStack)
		returnStack(resetStack)
	})
	t.Run("sentry rejects low gas", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		stack := newGasStack(1, 2)
		defer returnStack(stack)
		_, err := gasSStoreEIP3529(env.evm, newGasContract(addr(0x27), params.SstoreSentryGasEIP2200), stack, NewMemory(), 0)
		require.ErrorIs(t, err, ErrSstoreSentry)
	})
}

func TestEVMCompatCreateInitcodeMetering(t *testing.T) {
	env := newCompatGasEnv(t, true)
	contract := newGasContract(addr(0x30), 1_000_000)
	mem := NewMemory()

	// CREATE stack: size at Back(2).
	stack := newGasStack(32, 0, 0)
	gas, err := gasCreateEip3860(env.evm, contract, stack, mem, 0)
	require.NoError(t, err)
	require.Equal(t, params.InitCodeWordGas, gas)
	returnStack(stack)

	// CREATE2 charges initcode word gas plus Keccak word gas.
	stack = newGasStack(32, 0, 0)
	gas, err = gasCreate2Eip3860(env.evm, contract, stack, mem, 0)
	require.NoError(t, err)
	require.Equal(t, params.InitCodeWordGas+params.Sha3WordGas, gas)
	returnStack(stack)

	stack = newGasStack(params.MaxInitCodeSize+1, 0, 0)
	_, err = gasCreateEip3860(env.evm, contract, stack, mem, 0)
	require.ErrorIs(t, err, ErrMaxInitCodeSizeExceeded)
	returnStack(stack)

	stack = newGasStack(params.MaxInitCodeSize, 0, 0)
	gas, err = gasCreateEip3860(env.evm, contract, stack, mem, 0)
	require.NoError(t, err)
	require.Equal(t, params.InitCodeWordGas*((params.MaxInitCodeSize+31)/32), gas)
	returnStack(stack)

	// The compat jump table must actually route CREATE/CREATE2 through the EIP-3860 gas.
	on := newCompatGasEnv(t, true)
	stack = newGasStack(params.MaxInitCodeSize+1, 0, 0)
	_, err = on.evm.Interpreter.cfg.JumpTable[CREATE].dynamicGas(on.evm, contract, stack, mem, 0)
	require.ErrorIs(t, err, ErrMaxInitCodeSizeExceeded)
	returnStack(stack)
	stack = newGasStack(params.MaxInitCodeSize+1, 0, 0)
	_, err = on.evm.Interpreter.cfg.JumpTable[CREATE2].dynamicGas(on.evm, contract, stack, mem, 0)
	require.ErrorIs(t, err, ErrMaxInitCodeSizeExceeded)
	returnStack(stack)
}

// fundExecAccount credits the address in the evm exec account, the balance path
// MemoryStateDB.GetBalance uses when ethMapFromExecutor is not "coins".
func fundExecAccount(env *gapEnv, account vmcommon.Address, amount int64) {
	execAddr := address.ExecAddress(env.cfg.ExecName(evmtypes.ExecutorName))
	env.coins.SaveExecAccount(execAddr, &ctypes.Account{Addr: account.String(), Balance: amount})
}

func TestEVMCompatSelfdestructGas(t *testing.T) {
	env := newCompatGasEnv(t, true)
	contractAddr := addr(0x40)
	env.deploy(contractAddr, addr(0x01), []byte{0x00})
	contract := newGasContract(contractAddr, 100_000)

	// Cold beneficiary, empty, zero balance: only the cold surcharge.
	beneficiary := addr(0x41)
	stack := newGasStack(0x41)
	defer returnStack(stack)
	gas, err := gasSelfdestructEIP3529(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Equal(t, params.ColdAccountAccessCostEIP2929, gas)
	require.True(t, env.mdb.AddressInAccessList(beneficiary.String()), "the beneficiary becomes warm")

	// Same beneficiary: warm adds no surcharge (the warm cost is in the 5000 constant).
	gas, err = gasSelfdestructEIP3529(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Zero(t, gas)
	require.Zero(t, env.mdb.GetRefund(), "EIP-3529 removes the SELFDESTRUCT refund")

	// A non-zero balance paid to an empty beneficiary creates the account: 25000 extra.
	fundExecAccount(env, contractAddr, 1000)
	stack = newGasStack(0x42)
	defer returnStack(stack)
	gas, err = gasSelfdestructEIP3529(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Equal(t, params.ColdAccountAccessCostEIP2929+params.CreateBySelfdestructGas, gas)

	// A beneficiary that already holds a balance is not EIP-161 empty, so the payout does
	// not create an account and the 25000 is not charged (chain33's Exist would say false).
	fundExecAccount(env, addr(0x43), 7)
	stack = newGasStack(0x43)
	defer returnStack(stack)
	gas, err = gasSelfdestructEIP3529(env.evm, contract, stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Equal(t, params.ColdAccountAccessCostEIP2929, gas)
}

// With the fork off the legacy table still records the 24000 SELFDESTRUCT refund. Refunds are
// not applied to the used gas before ForkEVMCompat, so assert the refund counter directly.
func TestEVMCompatSelfdestructLegacyRefund(t *testing.T) {
	env := newCompatGasEnv(t, false)
	contractAddr := addr(0x46)
	env.deploy(contractAddr, addr(0x01), []byte{0x00})
	stack := newGasStack(0x47)
	defer returnStack(stack)

	gas, err := gasSelfdestruct(env.evm, newGasContract(contractAddr, 100_000), stack, NewMemory(), 0)
	require.NoError(t, err)
	require.Zero(t, gas, "the legacy SELFDESTRUCT dynamic part is only the refund")
	require.Equal(t, uint64(24000), env.mdb.GetRefund(),
		"fork off records the refund even though it never reaches the used gas")
}

func TestEVMCompatSelfdestructInstructionSet(t *testing.T) {
	on := newCompatGasEnv(t, true)
	selfdestruct := on.evm.Interpreter.cfg.JumpTable[SELFDESTRUCT]
	require.Equal(t, params.SelfdestructGasEIP150, selfdestruct.constantGas)

	off := newCompatGasEnv(t, false)
	require.Zero(t, off.evm.Interpreter.cfg.JumpTable[SELFDESTRUCT].constantGas,
		"fork off keeps the legacy zero base")
}

func TestEVMCompatCreateRejectsNonceOverflow(t *testing.T) {
	t.Run("fork on", func(t *testing.T) {
		env := newCompatGasEnv(t, true)
		caller := addr(0x50)
		env.deploy(caller, addr(0x01), []byte{0x00})
		env.mdb.SetNonce(caller.String(), math.MaxUint64)

		_, _, leftOverGas, err := env.evm.Create(AccountRef(caller), addr(0x51), []byte{0x00}, 100_000, "evm.test", "test", 0)
		require.ErrorIs(t, err, ErrNonceUintOverflow)
		require.Equal(t, uint64(100_000), leftOverGas, "the CREATE fails before consuming gas")
		require.Equal(t, uint64(math.MaxUint64), env.mdb.GetNonce(caller.String()), "the nonce is not wrapped")
	})
	t.Run("fork off", func(t *testing.T) {
		env := newCompatGasEnv(t, false)
		caller := addr(0x52)
		env.deploy(caller, addr(0x01), []byte{0x00})
		env.mdb.SetNonce(caller.String(), math.MaxUint64)

		_, _, _, err := env.evm.Create(AccountRef(caller), addr(0x53), []byte{0x00}, 100_000, "evm.test", "test", 0)
		require.NoError(t, err, "the legacy path keeps its behaviour")
	})
}

func TestEVMCompatRefundRevertsInReverseOrder(t *testing.T) {
	env := newCompatGasEnv(t, true)
	// The refund counter must revert correctly even when ForkEVMTransferRevert (which
	// originally introduced reverse-order reverts) is configured separately and stays off.
	env.cfg.SetDappFork(evmtypes.ExecutorName, evmtypes.ForkEVMTransferRevert, ctypes.MaxHeight)
	require.False(t, env.cfg.IsDappFork(1, evmtypes.ExecutorName, evmtypes.ForkEVMTransferRevert))

	env.mdb.Prepare(vmcommon.Hash{}, 0)
	snapshot := env.mdb.Snapshot()
	env.mdb.AddRefund(300)
	env.mdb.AddRefund(200)
	env.mdb.SubRefund(400)
	require.Equal(t, uint64(100), env.mdb.GetRefund())

	env.mdb.RevertToSnapshot(snapshot)
	require.Zero(t, env.mdb.GetRefund(), "a frame revert restores the refund counter to its entry value")
}

func TestEVMCompatPrepareAccessListWarmsTxContext(t *testing.T) {
	env := newCompatGasEnv(t, true)
	sender, target, coinbase := addr(0x50), addr(0x51), addr(0x52)
	env.evm.Coinbase = &coinbase
	env.mdb.Prepare(vmcommon.Hash{}, 0)

	env.evm.PrepareAccessList(sender, target)
	for _, a := range []vmcommon.Address{sender, target, coinbase} {
		require.True(t, env.mdb.AddressInAccessList(a.String()), "%s must be warm at tx start", a.String())
	}
	require.True(t, env.mdb.AddressInAccessList(addr(0x01).String()), "precompiles must be warm at tx start")
}
