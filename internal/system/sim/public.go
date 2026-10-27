package sim

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// FetchPublic implements system.PublicFetcher. A simulated server resolves
// no names, so only addresses written into the URL are checked.
func (p simPackages) FetchPublic(ctx context.Context, url string) (io.ReadCloser, error) {
	data, err := p.public(ctx, "fetch_public", url)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// FetchPublicSize implements system.PublicFetcher.
func (p simPackages) FetchPublicSize(ctx context.Context, url string) (int64, error) {
	data, err := p.public(ctx, "fetch_public_size", url)
	return int64(len(data)), err
}

func (p simPackages) public(ctx context.Context, op, url string) ([]byte, error) {
	if err := system.CheckPublicURL(url); err != nil {
		return nil, err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if err := m.record("packages", op, url); err != nil {
		return nil, err
	}
	data, ok := m.download(url)
	if !ok {
		return nil, fmt.Errorf("downloading %s: %w", url, system.ErrNotFound)
	}
	return data, nil
}

var _ system.PublicFetcher = simPackages{}
