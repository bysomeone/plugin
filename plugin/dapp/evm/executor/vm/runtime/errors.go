package runtime

import (
	"errors"
	"fmt"
)

// List evm execution errors
var (
	// ErrInvalidSubroutineEntry means that a BEGINSUB was reached via iteration,
	// as opposed to from a JUMPSUB instruction
	ErrOutOfGas          = errors.New("out of gas")
	ErrExecutionReverted = errors.New("execution reverted")
	ErrGasUintOverflow   = errors.New("gas uint64 overflow")
	// ErrSstoreSentry is returned by EIP-2200 net SSTORE metering when gasleft is at most
	// SSTORE_SENTRY_GAS (2300).
	ErrSstoreSentry = errors.New("not enough gas for reentrancy sentry")
	// ErrMaxInitCodeSizeExceeded is returned when CREATE/CREATE2 or a creation transaction
	// carries initcode larger than params.MaxInitCodeSize (EIP-3860).
	ErrMaxInitCodeSizeExceeded = errors.New("max initcode size exceeded")
	// ErrNonceUintOverflow is returned when a CREATE would increment the creator's nonce
	// past math.MaxUint64.
	ErrNonceUintOverflow = errors.New("nonce uint64 overflow")
)

// ErrStackUnderflow wraps an evm error when the items on the stack less
// than the minimal requirement.
type ErrStackUnderflow struct {
	stackLen int
	required int
}

func (e *ErrStackUnderflow) Error() string {
	return fmt.Sprintf("stack underflow (%d <=> %d)", e.stackLen, e.required)
}

// ErrStackOverflow wraps an evm error when the items on the stack exceeds
// the maximum allowance.
type ErrStackOverflow struct {
	stackLen int
	limit    int
}

func (e *ErrStackOverflow) Error() string {
	return fmt.Sprintf("stack limit reached %d (%d)", e.stackLen, e.limit)
}

// ErrInvalidOpCode wraps an evm error when an invalid opcode is encountered.
type ErrInvalidOpCode struct {
	opcode OpCode
}

func (e *ErrInvalidOpCode) Error() string { return fmt.Sprintf("invalid opcode: %s", e.opcode) }
