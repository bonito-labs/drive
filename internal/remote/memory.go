package remote

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Memory is a bucket for tests.
type Memory struct {
	mu      sync.Mutex
	objects map[string][]byte

	// Before runs ahead of a call and After once it has taken effect. An error
	// from either is what the caller gets, so After loses the answer. Set them
	// before the bucket is used.
	Before, After func(ctx context.Context, call, name string) error
}

func NewMemory() *Memory { return &Memory{objects: map[string][]byte{}} }

func (m *Memory) do(ctx context.Context, call, name string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.Before != nil {
		if err := m.Before(ctx, call, name); err != nil {
			return err
		}
	}
	m.mu.Lock()
	err := fn()
	m.mu.Unlock()
	if err == nil && m.After != nil {
		err = m.After(ctx, call, name)
	}
	return err
}

func (m *Memory) Create(ctx context.Context, name string, data []byte) error {
	return m.do(ctx, "create", name, func() error {
		if _, ok := m.objects[name]; ok {
			return ErrExists
		}
		m.objects[name] = bytes.Clone(data)
		return nil
	})
}

func (m *Memory) Put(ctx context.Context, name string, data []byte) error {
	return m.do(ctx, "put", name, func() error {
		m.objects[name] = bytes.Clone(data)
		return nil
	})
}

func (m *Memory) Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	var part []byte
	err := m.do(ctx, "get", name, func() error {
		data, ok := m.objects[name]
		if !ok {
			return fmt.Errorf("%s: %w", name, fs.ErrNotExist)
		}
		part = data[min(offset, int64(len(data))):]
		if length >= 0 {
			part = part[:min(length, int64(len(part)))]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(part)), nil
}

func (m *Memory) Size(ctx context.Context, name string) (size int64, err error) {
	err = m.do(ctx, "size", name, func() error {
		data, ok := m.objects[name]
		if !ok {
			return fmt.Errorf("%s: %w", name, fs.ErrNotExist)
		}
		size = int64(len(data))
		return nil
	})
	return size, err
}

func (m *Memory) Delete(ctx context.Context, name string) error {
	return m.do(ctx, "delete", name, func() error {
		delete(m.objects, name)
		return nil
	})
}

func (m *Memory) List(ctx context.Context, prefix, after string, fn func(Object) error) error {
	var found []Object
	if err := m.do(ctx, "list", prefix, func() error {
		for _, name := range slices.Sorted(maps.Keys(m.objects)) {
			if strings.HasPrefix(name, prefix) && name > after {
				found = append(found, Object{Name: name, Size: int64(len(m.objects[name]))})
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, o := range found {
		if err := fn(o); err != nil {
			return err
		}
	}
	return nil
}
