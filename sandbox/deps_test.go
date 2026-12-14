package sandbox

import (
	"context"
	"runtime"
	"testing"
)

func TestCheckDependenciesRepairablePolicy(t *testing.T) {
	rep := CheckDependencies(context.Background(), true, true, 0, 1)
	byID := map[string]DepCheckItem{}
	for _, it := range rep.Items {
		byID[it.ID] = it
	}

	if mcpItem, ok := byID["mcp"]; !ok {
		t.Fatalf("expected mcp item in CheckDependencies report")
	} else if mcpItem.Repairable {
		t.Fatalf("expected mcp (IDA/x64dbg) Repairable=false, got true")
	}

	for _, id := range []string{"build_essential", "gdb", "binutils", "python3"} {
		it, ok := byID[id]
		if !ok {
			t.Fatalf("missing toolchain item %q", id)
		}
		if !it.Repairable {
			t.Fatalf("expected toolchain item %q Repairable=true", id)
		}
	}

	if runtime.GOOS == "windows" {
		wslIt, ok := byID["wsl2"]
		if !ok {
			t.Fatalf("expected wsl2 item on Windows")
		}
		if !wslIt.Repairable {
			t.Fatalf("expected wsl2 Repairable=true on Windows")
		}
	}
}

func TestRepairDependencyUnsupportedID(t *testing.T) {
	if _, err := RepairDependency(context.Background(), "ida_pro_gui"); err == nil {
		t.Fatalf("expected error for unsupported/excluded dependency")
	}
}
