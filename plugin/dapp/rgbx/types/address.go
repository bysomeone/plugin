package types

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/33cn/chain33/common/address"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// ToString encode to string
func (o *OutPoint) ToString() string {
	if o == nil {
		return "nil-OutPoint"
	}
	return FormatUtxo(o.Hash, o.Index)
}

// FormatUtxo format utxo as string
func FormatUtxo(hash string, index uint32) string {

	buf := make([]byte, 2*chainhash.HashSize+1, 2*chainhash.HashSize+1+10)
	copy(buf, hash)
	buf[2*chainhash.HashSize] = ':'
	buf = strconv.AppendUint(buf, uint64(index), 10)
	return string(buf)
}

// FromString decode from string
func (o *OutPoint) FromString(s string) error {

	strs := strings.Split(s, ":")
	if len(strs) != 2 {
		return fmt.Errorf("invalid outpoint: %s", s)
	}

	o.Hash = strs[0]
	v, err := strconv.ParseInt(strs[1], 10, 32)
	if err != nil {
		return err
	}
	o.Index = uint32(v)
	return nil
}

// NewOutPointFromString new out point
func NewOutPointFromString(s string) (*OutPoint, error) {
	o := &OutPoint{}
	err := o.FromString(s)
	return o, err
}

// IsUtxoAddress check if utxo address
func IsUtxoAddress(addr string) bool {

	if strings.Contains(addr, ":") && len(addr) > 2*chainhash.HashSize {
		return true
	}
	return false
}

// CanonicalAddress returns the canonical spelling of a chain33 address string used as a
// state key, registry key or comparison operand: eth-format addresses (0x...) are lowercased
// (chain33's address.FormatEthAddress convention), all other formats (btc/base58, utxo forms,
// arbitrary labels) are returned unchanged.
//
// Note: the frozen P2WSH derivation functions (DeriveDepositPkScript and friends) hash the raw
// userID bytes and never normalize. Callers must pass an already-canonical userID; eth-format
// deposit labels are always the lowercase form produced by tx.From().
func CanonicalAddress(addr string) string {
	if address.IsEthAddress(addr) {
		return address.FormatEthAddress(addr)
	}
	return addr
}
