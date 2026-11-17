package ai

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server runs llama.cpp's benchmark, measuring speeds that
// go by the model file's size and the threads, as a real server's would,
// so the speed test runs in development and in tests.
func init() {
	sim.RegisterProgram(llamaDir()+"/llama-bench", simBench)
	// systemd-run passes on what the benchmark writes, with --pipe.
	sim.RegisterTransient(benchUnit+"-", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		return simBench(ctx, m, system.Command{Path: u.Command[0], Args: u.Command[1:]})
	})
}

func simBench(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	var model string
	threads := 1
	for i := 0; i+1 < len(cmd.Args); i++ {
		switch cmd.Args[i] {
		case "-m":
			model = cmd.Args[i+1]
		case "-t":
			fmt.Sscanf(cmd.Args[i+1], "%d", &threads)
		}
	}
	fi, err := m.Backend().Files.Stat(ctx, model)
	if err != nil {
		return system.Output{Stderr: []byte("error: failed to load model '" + model + "'\n"), ExitCode: 1}, nil
	}
	gb := max(float64(fi.Size)/float64(1<<30), 0.25)
	gen := 18 * float64(threads) / gb / 4
	out, _ := json.Marshal([]benchResult{
		{NPrompt: 128, AvgTS: gen * 9},
		{NGen: 64, AvgTS: gen},
	})
	return system.Output{Stdout: out}, nil
}
