package telemetry

import (
	"context"

	"github.com/truvity/pdf/storage"
)

// WrapStore adds a span to each read and write of the object store: "storage.get"
// and "storage.put". A span carries the size in bytes and nothing about the key.
// Presigning and Head do no I/O worth a span.
func WrapStore(s storage.Store, t *Telemetry) storage.Store {
	if t == nil {
		return s
	}
	return &tracedStore{Store: s, t: t}
}

type tracedStore struct {
	storage.Store
	t *Telemetry
}

// Unwrap returns the store underneath (see api.New, which looks for the
// directory store's object handler).
func (s *tracedStore) Unwrap() storage.Store { return s.Store }

func (s *tracedStore) Get(ctx context.Context, key string, limit int64) ([]byte, error) {
	ctx, span := s.t.Start(ctx, "storage.get")
	defer span.End()
	b, err := s.Store.Get(ctx, key, limit)
	if err == nil {
		span.SetAttributes(attrInt(KeyBytesIn, len(b)))
	}
	return b, err
}

func (s *tracedStore) Put(ctx context.Context, key string, data []byte, pages int) (bool, error) {
	ctx, span := s.t.Start(ctx, "storage.put")
	defer span.End()
	span.SetAttributes(attrInt(KeyBytesOut, len(data)))
	return s.Store.Put(ctx, key, data, pages)
}
