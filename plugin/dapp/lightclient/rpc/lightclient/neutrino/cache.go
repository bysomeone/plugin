package neutrino

import (
	"math"
	"sync"

	rtypes "github.com/33cn/plugin/plugin/dapp/rgbx/types"
)

type pendingTxCache struct {
	lock         sync.RWMutex
	pendingCache map[string]*rtypes.PendingTx
}

func newPendingTxCache(size int) *pendingTxCache {
	return &pendingTxCache{pendingCache: make(map[string]*rtypes.PendingTx, size)}
}

func (p *pendingTxCache) addTx(hash string, value *rtypes.PendingTx) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.pendingCache[hash] = value
}

func (p *pendingTxCache) getTx(hash string) *rtypes.PendingTx {
	p.lock.RLock()
	defer p.lock.RUnlock()
	return p.pendingCache[hash]
}

func (p *pendingTxCache) removeTx(hash string) *rtypes.PendingTx {
	p.lock.Lock()
	defer p.lock.Unlock()
	tx := p.pendingCache[hash]
	delete(p.pendingCache, hash)
	return tx
}

func (p *pendingTxCache) getMinPendingHeight() int64 {
	minHeight, ok := p.minPendingHeight()
	if !ok {
		return math.MaxInt64
	}
	return minHeight
}

// minPendingHeight returns the lowest pending tx block height and whether the cache is non-empty.
func (p *pendingTxCache) minPendingHeight() (int64, bool) {
	p.lock.RLock()
	defer p.lock.RUnlock()
	if len(p.pendingCache) == 0 {
		return 0, false
	}
	minHeight := int64(math.MaxInt64)
	for _, tx := range p.pendingCache {
		if tx != nil && tx.TxBlockHeight < minHeight {
			minHeight = tx.TxBlockHeight
		}
	}
	if minHeight == math.MaxInt64 {
		return 0, false
	}
	return minHeight, true
}
