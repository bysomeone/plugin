// Copyright Fuzamei Corp. 2018 All Rights Reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package executor

// Fork-gated coverage for ForkEVMCompat: PUSH0 (EIP-3855), BASEFEE (EIP-3198),
// MCOPY (EIP-5656) and TLOAD/TSTORE (EIP-1153).

import (
	"encoding/binary"
	"testing"

	"github.com/33cn/chain33/common/address"
	"github.com/33cn/chain33/system/address/btc"
	ctypes "github.com/33cn/chain33/types"
	vcomm "github.com/33cn/plugin/plugin/dapp/evm/executor/vm/common"
	"github.com/33cn/plugin/plugin/dapp/evm/executor/vm/state"
	evmtypes "github.com/33cn/plugin/plugin/dapp/evm/types"
	"github.com/stretchr/testify/require"
)

// Runtime bytecode for the enabled-fork cases. Each program stores its result at memory
// offset 0 and returns one 32-byte word.

// PUSH0; ISZERO; MSTORE(0, 1); RETURN(0, 32)
var push0Code = []byte{
	0x5f,       // PUSH0
	0x15,       // ISZERO -> 1
	0x60, 0x00, // PUSH1 0 (memory offset)
	0x52,       // MSTORE
	0x60, 0x20, // PUSH1 32 (return size)
	0x60, 0x00, // PUSH1 0 (return offset)
	0xf3, // RETURN
}

// BASEFEE; ISZERO; MSTORE(0, 1); RETURN(0, 32)
var baseFeeCode = []byte{
	0x48,       // BASEFEE
	0x15,       // ISZERO -> 1
	0x60, 0x00, // PUSH1 0
	0x52,       // MSTORE
	0x60, 0x20, // PUSH1 32
	0x60, 0x00, // PUSH1 0
	0xf3, // RETURN
}

// MSTORE(0, 0x2a); MCOPY(dest=32, src=0, len=32); RETURN(32, 32)
var mcopyCode = []byte{
	0x60, 0x2a, // PUSH1 0x2a
	0x60, 0x00, // PUSH1 0
	0x52,       // MSTORE
	0x60, 0x20, // PUSH1 32 (length)
	0x60, 0x00, // PUSH1 0 (source offset)
	0x60, 0x20, // PUSH1 32 (destination offset, top of stack)
	0x5e,       // MCOPY
	0x60, 0x20, // PUSH1 32 (return size)
	0x60, 0x20, // PUSH1 32 (return offset)
	0xf3, // RETURN
}

// MSTORE(0, 0x11); MSTORE(32, 0x22); MCOPY(dest=16, src=0, len=32) overlaps both;
// RETURN(0, 64). A correct copy leaves 0x11 at offset 47 and 0x22 at offset 63, while a
// byte-by-byte forward copy would smear the source over itself.
var mcopyOverlapCode = []byte{
	0x60, 0x11, // PUSH1 0x11
	0x60, 0x00, // PUSH1 0
	0x52,       // MSTORE
	0x60, 0x22, // PUSH1 0x22
	0x60, 0x20, // PUSH1 32
	0x52,       // MSTORE
	0x60, 0x20, // PUSH1 32 (length)
	0x60, 0x00, // PUSH1 0 (source offset)
	0x60, 0x10, // PUSH1 16 (destination offset)
	0x5e,       // MCOPY
	0x60, 0x40, // PUSH1 64 (return size)
	0x60, 0x00, // PUSH1 0 (return offset)
	0xf3, // RETURN
}

// TSTORE(key=1, value=0x2a); TLOAD(1); MSTORE(0, value); RETURN(0, 32)
var transientStorageCode = []byte{
	0x60, 0x2a, // PUSH1 0x2a (value)
	0x60, 0x01, // PUSH1 1 (key, top of stack)
	0x5d,       // TSTORE
	0x60, 0x01, // PUSH1 1 (key)
	0x5c,       // TLOAD
	0x60, 0x00, // PUSH1 0
	0x52,       // MSTORE
	0x60, 0x20, // PUSH1 32
	0x60, 0x00, // PUSH1 0
	0xf3, // RETURN
}

// With empty calldata: TSTORE(key=1, value=0x2a). Then TLOAD(1) and return it.
// With any calldata: skip the store and return TLOAD(1), which must be zero in a new tx.
var transientStorageTxCode = []byte{
	0x36,       // CALLDATASIZE
	0x60, 0x09, // PUSH1 9 (jump destination)
	0x57,       // JUMPI
	0x60, 0x2a, // PUSH1 0x2a (value)
	0x60, 0x01, // PUSH1 1 (key)
	0x5d,       // TSTORE
	0x5b,       // JUMPDEST @9
	0x60, 0x01, // PUSH1 1 (key)
	0x5c,       // TLOAD
	0x60, 0x00, // PUSH1 0
	0x52,       // MSTORE
	0x60, 0x20, // PUSH1 32
	0x60, 0x00, // PUSH1 0
	0xf3, // RETURN
}

// With empty calldata: DELEGATECALL self with one byte of calldata (the inner frame
// TSTOREs the same slot twice and then REVERTs), POP the status, then TLOAD(0) and return
// it. With calldata: the inner frame.
//
// The inner frame runs through DELEGATECALL, so it writes transient storage under the outer
// contract address; the revert must still roll that write back. Writing the slot twice checks
// that the rollback restores the frame-entry value and not the intermediate one.
var transientStorageRollbackCode = []byte{
	0x36,       // CALLDATASIZE
	0x60, 0x1d, // PUSH1 29 (inner frame offset)
	0x57,       // JUMPI
	0x60, 0x00, // PUSH1 0 (retSize)
	0x60, 0x00, // PUSH1 0 (retOffset)
	0x60, 0x01, // PUSH1 1 (inSize)
	0x60, 0x00, // PUSH1 0 (inOffset)
	0x30,             // ADDRESS (self)
	0x61, 0xff, 0xff, // PUSH2 0xffff (gas)
	0xf4,       // DELEGATECALL
	0x50,       // POP
	0x60, 0x00, // PUSH1 0 (key)
	0x5c,       // TLOAD
	0x60, 0x00, // PUSH1 0
	0x52,       // MSTORE
	0x60, 0x20, // PUSH1 32
	0x60, 0x00, // PUSH1 0
	0xf3,       // RETURN
	0x5b,       // JUMPDEST @29 (inner frame)
	0x60, 0x2a, // PUSH1 0x2a (value)
	0x60, 0x00, // PUSH1 0 (key)
	0x5d,       // TSTORE
	0x60, 0x2b, // PUSH1 0x2b (value)
	0x60, 0x00, // PUSH1 0 (key)
	0x5d,       // TSTORE
	0x60, 0x00, // PUSH1 0
	0x60, 0x00, // PUSH1 0
	0xfd, // REVERT
}

func newCompatOpcodesConfig(t *testing.T, enabled bool) *ctypes.Chain33Config {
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
	require.Equal(t, enabled, cfg.IsDappFork(0, evmtypes.ExecutorName, evmtypes.ForkEVMCompat))
	return cfg
}

func callReturnData(t *testing.T, receipt *ctypes.Receipt) []byte {
	t.Helper()
	for _, log := range receipt.GetLogs() {
		if log.GetTy() != evmtypes.TyLogCallContract {
			continue
		}
		var contract evmtypes.ReceiptEVMContract
		require.NoError(t, ctypes.Decode(log.GetLog(), &contract))
		return contract.Ret
	}
	t.Fatal("receipt has no TyLogCallContract log")
	return nil
}

func callContract(t *testing.T, cfg *ctypes.Chain33Config, exec *EVMExecutor, contractAddr string, input []byte) *ctypes.Receipt {
	t.Helper()
	receipt, err := exec.Exec(makeCallTx(cfg, roleLegitUser, contractAddr, input, 0), 0)
	require.NoError(t, err)
	require.Equal(t, int32(ctypes.ExecOk), receipt.GetTy())
	applyReceiptKV(t, exec, receipt)
	return receipt
}

func uint64Word(v uint64) []byte {
	word := make([]byte, 32)
	binary.BigEndian.PutUint64(word[24:], v)
	return word
}

func TestEVMCompatOpcodesDisabled(t *testing.T) {
	cfg := newCompatOpcodesConfig(t, false)
	exec := newTestExecutor(t, cfg, 0)

	// The new bytes must stay invalid opcodes when the fork is off. Only the byte that is
	// actually executed matters, so a single unknown opcode followed by STOP is enough.
	for _, tc := range []struct {
		name string
		op   byte
	}{
		{"PUSH0", 0x5f},
		{"BASEFEE", 0x48},
		{"MCOPY", 0x5e},
		{"TLOAD", 0x5c},
		{"TSTORE", 0x5d},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contractAddr := deployCode(t, cfg, exec, []byte{tc.op, 0x00})
			_, err := exec.Exec(makeCallTx(cfg, roleLegitUser, contractAddr, nil, 0), 0)
			require.Error(t, err)
			require.Contains(t, err.Error(), "invalid opcode")
		})
	}
}

func TestEVMCompatOpcodesEnabled(t *testing.T) {
	cfg := newCompatOpcodesConfig(t, true)
	exec := newTestExecutor(t, cfg, 0)

	t.Run("PUSH0", func(t *testing.T) {
		contractAddr := deployCode(t, cfg, exec, push0Code)
		ret := callReturnData(t, callContract(t, cfg, exec, contractAddr, nil))
		require.Equal(t, uint64Word(1), ret, "PUSH0 must push zero, so ISZERO yields one")
	})

	t.Run("BASEFEE", func(t *testing.T) {
		contractAddr := deployCode(t, cfg, exec, baseFeeCode)
		ret := callReturnData(t, callContract(t, cfg, exec, contractAddr, nil))
		require.Equal(t, uint64Word(1), ret, "BASEFEE returns zero because chain33 has no base fee")
	})

	t.Run("MCOPY", func(t *testing.T) {
		contractAddr := deployCode(t, cfg, exec, mcopyCode)
		ret := callReturnData(t, callContract(t, cfg, exec, contractAddr, nil))
		require.Equal(t, uint64Word(0x2a), ret, "MCOPY must move the stored word to offset 32")
	})

	t.Run("MCOPY overlapping", func(t *testing.T) {
		contractAddr := deployCode(t, cfg, exec, mcopyOverlapCode)
		ret := callReturnData(t, callContract(t, cfg, exec, contractAddr, nil))
		require.Len(t, ret, 64)
		require.Zero(t, ret[31], "the word at offset 0 must be overwritten by the copy")
		require.Equal(t, byte(0x11), ret[47], "the copied source must land at offset 32..47")
		require.Equal(t, byte(0x22), ret[63], "the second word must keep its tail")
	})

	t.Run("TSTORE and TLOAD", func(t *testing.T) {
		contractAddr := deployCode(t, cfg, exec, transientStorageCode)
		ret := callReturnData(t, callContract(t, cfg, exec, contractAddr, nil))
		require.Equal(t, uint64Word(0x2a), ret, "TLOAD must see the value written by TSTORE in the same tx")
	})
}

func TestEVMCompatOpcodesTransientStorageLifecycle(t *testing.T) {
	cfg := newCompatOpcodesConfig(t, true)
	exec := newTestExecutor(t, cfg, 0)
	contractAddr := deployCode(t, cfg, exec, transientStorageTxCode)

	t.Run("write is visible in the same transaction", func(t *testing.T) {
		ret := callReturnData(t, callContract(t, cfg, exec, contractAddr, nil))
		require.Equal(t, uint64Word(0x2a), ret)
	})

	t.Run("cleared between transactions", func(t *testing.T) {
		ret := callReturnData(t, callContract(t, cfg, exec, contractAddr, []byte{0x01}))
		require.Equal(t, uint64Word(0), ret, "transient storage must not outlive the transaction")
	})

	// The executor rebuilds its MemoryStateDB for every Exec, so the case above cannot prove
	// Prepare itself clears the map. Drive the state object directly for that.
	t.Run("Prepare clears the map", func(t *testing.T) {
		mdb := &state.MemoryStateDB{}
		addr := "0x0000000000000000000000000000000000000001"
		key := vcomm.Hash{31: 0x01}
		value := vcomm.Hash{31: 0x2a}

		mdb.Prepare(vcomm.Hash{31: 0xaa}, 0)
		mdb.SetTransientState(addr, key, value)
		require.Equal(t, value, mdb.GetTransientState(addr, key))

		mdb.Prepare(vcomm.Hash{31: 0xbb}, 1)
		require.Equal(t, vcomm.Hash{}, mdb.GetTransientState(addr, key))
	})
}

func TestEVMCompatOpcodesTransientStorageRollback(t *testing.T) {
	cfg := newCompatOpcodesConfig(t, true)
	exec := newTestExecutor(t, cfg, 0)
	contractAddr := deployCode(t, cfg, exec, transientStorageRollbackCode)

	ret := callReturnData(t, callContract(t, cfg, exec, contractAddr, nil))
	require.Equal(t, uint64Word(0), ret, "a reverted inner call must roll back its transient write")
}
