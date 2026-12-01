// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package driver

import "context"

// PreallocateMemory has QEMU take all guest memory from the host at start
// instead of as the guest first uses it. The embedding application sets it
// before the VM starts.
var PreallocateMemory bool

// MemoryBalloon adjusts guest memory within the configured boot capacity.
// Acceptance is asynchronous; callers must observe the guest before reclaiming more.
type MemoryBalloon interface {
	SetMemoryTarget(context.Context, uint64) error
}
