package sysmetrics

import "testing"

func TestComputeWindowsCPUDelta(t *testing.T) {
	prev := windowsStatSnap{
		cores: []windowsCoreTicks{
			{idle: 1000, kernel: 1200, user: 300}, // sys=200
			{idle: 2000, kernel: 2100, user: 400}, // sys=100
		},
	}
	cur := windowsStatSnap{
		cores: []windowsCoreTicks{
			{idle: 1500, kernel: 1800, user: 500}, // dIdle=500, dKernel=600 -> dSys=100, dUser=200, total=800 -> busy=37.5%, user=25%, sys=12.5%, idle=62.5%
			{idle: 2400, kernel: 2700, user: 800}, // dIdle=400, dKernel=600 -> dSys=200, dUser=400, total=1000 -> busy=60%, user=40%, sys=20%, idle=40%
		},
	}
	snap, ok := computeWindowsCPUDelta(prev, cur)
	if !ok || snap.Percent == nil || len(snap.PerCore) != 2 {
		t.Fatalf("computeWindowsCPUDelta failed: ok=%v snap=%+v", ok, snap)
	}
	// Aggregate: dIdle=900, dSys=300, dUser=600, total=1800 -> busy=50.0%, user=33.3%, sys=16.7%, idle=50.0%
	if *snap.Percent != 50.0 || *snap.UserPercent != 33.3 || *snap.SystemPercent != 16.7 || *snap.IdlePercent != 50.0 {
		t.Fatalf("unexpected aggregate delta: %+v", snap)
	}
	if snap.PerCore[0].Percent != 37.5 || snap.PerCore[1].Percent != 60.0 {
		t.Fatalf("unexpected per-core delta: %+v", snap.PerCore)
	}
}
