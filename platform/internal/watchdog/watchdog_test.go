package watchdog

import (
	"testing"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/wdt"
)

type fakeHardware struct {
	started time.Duration
	mode    wdt.ResetMode
	kicks   int
}

func (f *fakeHardware) Start(d time.Duration, m wdt.ResetMode) { f.started, f.mode = d, m }
func (f *fakeHardware) Kick()                                  { f.kicks++ }
func (f *fakeHardware) Remaining() time.Duration               { return 7 * time.Second }

func TestArmStartsTheHardware(t *testing.T) {
	hw := &fakeHardware{}
	timer := Arm(hw, DefaultTimeout)
	if hw.started != DefaultTimeout || hw.mode != wdt.ResetSoC {
		t.Errorf("started %v in mode %v, want %v and ResetSoC", hw.started, hw.mode, DefaultTimeout)
	}
	if timer.Timeout() != DefaultTimeout || timer.Remaining() != 7*time.Second {
		t.Errorf("Timeout %v, Remaining %v", timer.Timeout(), timer.Remaining())
	}
	timer.Kick()
	if hw.kicks != 1 {
		t.Errorf("kicks = %d, want 1", hw.kicks)
	}
}

func TestBootKickEndsWithTheBoot(t *testing.T) {
	hw := &fakeHardware{}
	timer := Arm(hw, DefaultTimeout)
	timer.BootKick()
	timer.BootKick()
	if hw.kicks != 2 {
		t.Errorf("kicks = %d during the boot, want 2", hw.kicks)
	}
	timer.Kick()
	timer.BootKick()
	if hw.kicks != 3 {
		t.Errorf("kicks = %d, want only the one of the feeder after its first", hw.kicks)
	}
}
