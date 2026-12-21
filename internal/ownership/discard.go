// Package ownership identifies diagnostic causes whose resources were released.
package ownership

import (
	"errors"
	"reflect"
	"sync"
)

// One stateless adapter function per payload type. No calls or resources are stored here.
//
//nolint:gochecknoglobals // Shared by independently released adapters and the generic executor.
var snapshots sync.Map

// Register installs the type-specific snapshot function once.
func Register[T any](capture func(any, T, error, any) (func(T) bool, func() error)) {
	snapshots.LoadOrStore(reflect.TypeFor[T](), capture)
}

// DiscardedError keeps pre-cleanup identities private while preserving the cause.
type DiscardedError[T any] struct {
	cause       error
	matches     func(T) bool
	failedOwner any
	cleanup     error
	finish      func() error
}

// Capture records adapter identities before user cleanup can clear response fields.
func Capture[Req, T any](request Req, payload T, cause error, owner any) (*DiscardedError[T], bool) {
	raw, _ := snapshots.Load(reflect.TypeFor[T]())
	capture, ok := raw.(func(any, T, error, any) (func(T) bool, func() error))
	if !ok {
		return nil, false
	}
	match, finish := capture(request, payload, cause, owner)
	if owner == nil {
		return nil, false
	}
	if match == nil {
		return nil, true
	}
	return &DiscardedError[T]{cause: cause, matches: match, finish: finish, failedOwner: nil, cleanup: nil}, false
}

func (d *DiscardedError[T]) Matches(resource T) bool { return d.matches(resource) }

// Finish completes work discovered by the owner's callbacks before fallthrough.
func (d *DiscardedError[T]) Finish(err error) error {
	if d == nil || d.finish == nil {
		return err
	}
	finish := d.finish
	d.finish = nil
	if extra := finish(); extra != nil {
		return errors.Join(err, extra)
	}
	return err
}

// Failed preserves the partial owner. Cleanup may introduce additional live resources.
func (d *DiscardedError[T]) Failed(owner any, cleanup error) error {
	d.failedOwner = owner
	d.cleanup = cleanup
	d.cause = errors.Join(d.cause, cleanup)
	return d
}

func (d *DiscardedError[T]) Cleanup() error { return d.cleanup }
func (d *DiscardedError[T]) Retained(owner any) bool {
	return d.failedOwner != nil && d.failedOwner == owner
}
func (d *DiscardedError[T]) Error() string { return d.cause.Error() }
func (d *DiscardedError[T]) Unwrap() error { return d.cause }
