// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

//go:build integration

package runtime

import "testing"

// TestProvisionerPodmanRoundTrip is the live Podman counterpart of
// TestProvisionerDockerRoundTrip (acceptance criterion 6b, finding 5a part D).
// It runs the identical Provisioner/Runtime round-trip through NewPodman against
// a real Podman compat socket, with the same Watch/Inspect/Kill/Stop coverage,
// proving that WithAPIVersionNegotiation negotiates a working API version
// against Podman and that the shared engineClient behaves the same on both
// engines (including Podman's "remove"->EventDestroy compat-event quirk, which
// the shared mapping and the destroy-event assertion in the round-trip cover).
//
// It takes its engine from livePodman, so it runs only under the integration
// build tag, and it skips when no Podman socket is there unless
// CORE_ITEST_REQUIRE=1 makes that a failure. test/integration/run-podman.sh
// runs it against a throwaway rootful Podman.
func TestProvisionerPodmanRoundTrip(t *testing.T) {
	e := livePodman(t)
	runProvisionerRoundTrip(t, e.rt, e.engine)
}
