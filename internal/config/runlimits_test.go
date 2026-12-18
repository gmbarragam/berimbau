package config_test

import (
	"strings"
	"testing"
)

func TestRunTasksMaxDefault(t *testing.T) {
	c, err := load(t, base)
	if err != nil || c.RunTasksMax != 4096 || c.RunCPUPercent != 0 {
		t.Fatalf("Load = %+v, %v; want run_tasks_max 4096 and run_cpu_percent 0", c, err)
	}
}

func TestRunTasksMaxZero(t *testing.T) {
	c, err := load(t, base+"run_tasks_max = 0\nrun_cpu_percent = 50\n")
	if err != nil || c.RunTasksMax != 0 || c.RunCPUPercent != 50 {
		t.Fatalf("Load = %+v, %v; want run_tasks_max 0 (no limit) and run_cpu_percent 50", c, err)
	}
}

func TestRunTasksMaxNegativeIsError(t *testing.T) {
	_, err := load(t, base+"run_tasks_max = -1\n")
	if err == nil || !strings.Contains(err.Error(), "run_tasks_max") {
		t.Fatalf("error = %v, want it to name run_tasks_max", err)
	}
}

func TestRunCPUPercentNotANumber(t *testing.T) {
	_, err := load(t, base+"run_cpu_percent = \"half\"\n")
	if err == nil || !strings.Contains(err.Error(), "run_cpu_percent") {
		t.Fatalf("error = %v, want it to name run_cpu_percent", err)
	}
}
