package service

import (
	"context"
	"sync"
)

// compositeResolveMemo 让一次批量解析（广场逐模型 Resolve）内复用目标分组、路由和候选账号，
// 否则每个模型都要重查 DB 和调度快照。只由调用方显式挂到 ctx 上；网关请求不带，保持实时读取。
// 缓存的切片在调用方之间共享，只读使用。
type compositeResolveMemo struct {
	mu       sync.Mutex
	targets  map[int64][]CompositeGroupTarget
	routes   map[int64][]CompositeModelRoute
	accounts map[compositeAccountsKey][]Account
}

type compositeAccountsKey struct {
	groupID  int64
	platform string
}

type compositeResolveMemoCtxKey struct{}

func withCompositeResolveMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, compositeResolveMemoCtxKey{}, &compositeResolveMemo{
		targets:  map[int64][]CompositeGroupTarget{},
		routes:   map[int64][]CompositeModelRoute{},
		accounts: map[compositeAccountsKey][]Account{},
	})
}

// memoLoad 有 memo 时按 key 复用 load 的结果（错误不缓存），否则直接 load。
func memoLoad[K comparable, V any](ctx context.Context, pick func(*compositeResolveMemo) map[K]V, key K, load func() (V, error)) (V, error) {
	memo, _ := ctx.Value(compositeResolveMemoCtxKey{}).(*compositeResolveMemo)
	if memo == nil {
		return load()
	}
	memo.mu.Lock()
	v, ok := pick(memo)[key]
	memo.mu.Unlock()
	if ok {
		return v, nil
	}
	v, err := load()
	if err != nil {
		return v, err
	}
	memo.mu.Lock()
	pick(memo)[key] = v
	memo.mu.Unlock()
	return v, nil
}
