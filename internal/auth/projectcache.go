package auth

import (
	"context"
	"sync"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// listKey is whose project list a cached list is: the user and company of
// the access token it was read with.
type listKey struct {
	uid     string
	company string
}

// projectList is the project list of one user.
type projectList struct {
	key   listKey
	items []emma.Project
}

// projectCache keeps the project list of the signed-in user (local mode,
// L5): a scoped call needs the project's group, which only the list has,
// and reading every page of it per call would make each call two or more
// requests. A read is shared by concurrent callers of the same user; a
// failed read is not kept; a list of another user is not served.
type projectCache struct {
	mu          sync.Mutex
	list        *projectList
	inflight    *flight[[]emma.Project]
	inflightKey listKey
}

// get returns the cached list of key, reading it when there is none.
func (c *projectCache) get(ctx context.Context, key listKey, fetch func(context.Context) ([]emma.Project, error)) ([]emma.Project, error) {
	c.mu.Lock()
	if c.list != nil && c.list.key == key {
		items := c.list.items
		c.mu.Unlock()
		return items, nil
	}
	f := c.read(ctx, key, fetch)
	c.mu.Unlock()
	return f.wait(ctx)
}

// refresh reads the list of key and keeps it in place of the cached one;
// it joins a read of key that is under way.
func (c *projectCache) refresh(ctx context.Context, key listKey, fetch func(context.Context) ([]emma.Project, error)) ([]emma.Project, error) {
	c.mu.Lock()
	f := c.read(ctx, key, fetch)
	c.mu.Unlock()
	return f.wait(ctx)
}

// read returns the read of key under way, or starts one. A read keeps its
// list only when no read of another key started after it. c.mu is held.
func (c *projectCache) read(ctx context.Context, key listKey, fetch func(context.Context) ([]emma.Project, error)) *flight[[]emma.Project] {
	if c.inflight != nil && c.inflightKey == key {
		return c.inflight
	}
	var f *flight[[]emma.Project]
	f = startFlight(ctx, func(ctx context.Context) ([]emma.Project, error) {
		items, err := fetch(ctx)
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.inflight == f {
			c.inflight = nil
			if err == nil {
				c.list = &projectList{key: key, items: items}
			}
		}
		return items, err
	})
	c.inflight, c.inflightKey = f, key
	return f
}
