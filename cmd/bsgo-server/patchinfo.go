package main

import (
	"context"

	"github.com/openSUSE/bsgo/pkg/patchinfo/builder"
)

var _ builder.Store = (*s3DoDAdapter)(nil)

// CopyObject copies inside the bucket.
func (a *s3DoDAdapter) CopyObject(ctx context.Context, srcKey, dstKey string) error {
	return a.storage.CopyObject(ctx, srcKey, dstKey)
}

// DeleteObject deletes an object.
func (a *s3DoDAdapter) DeleteObject(ctx context.Context, key string) error {
	return a.storage.DeleteObject(ctx, key)
}

// ListKeys returns the keys of all objects below prefix.
func (a *s3DoDAdapter) ListKeys(ctx context.Context, prefix string) ([]string, error) {
	objs, err := a.storage.ListObjects(ctx, prefix)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(objs))
	for i, o := range objs {
		keys[i] = o.Key
	}
	return keys, nil
}
