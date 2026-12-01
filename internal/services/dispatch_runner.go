package services

import (
	"context"

	"windshift/internal/models"
)

// KindDispatchRunner selects the execution mode for a claimed job.
type KindDispatchRunner struct {
	CodingAgent Runner
	Container   Runner
}

// Run implements Runner.
func (r *KindDispatchRunner) Run(ctx context.Context, input RunInput, emit EventSink) RunnerResult {
	switch input.Kind {
	case "", models.JobKindCodingAgent:
		if r.CodingAgent == nil {
			return RunnerResult{Status: models.AgentRunStatusFailed, Error: "no coding-agent runner configured"}
		}
		return r.CodingAgent.Run(ctx, input, emit)
	default:
		if r.Container == nil {
			return RunnerResult{Status: models.AgentRunStatusFailed, Error: "no container runner configured for job kind " + input.Kind}
		}
		return r.Container.Run(ctx, input, emit)
	}
}

// ContainerImageRunner runs an image supplied by the job without agent RPC.
type ContainerImageRunner struct {
	DockerBinary string
	Env          map[string]string
	ExtraArgs    []string

	Network   string
	PidsLimit int
	Memory    string
	CPUs      string
}

// Run implements Runner.
func (r *ContainerImageRunner) Run(ctx context.Context, input RunInput, emit EventSink) RunnerResult {
	if input.Image == "" {
		return RunnerResult{Status: models.AgentRunStatusFailed, Error: "container job has no image"}
	}
	dr := &DockerRunner{
		Image:        input.Image,
		DockerBinary: r.DockerBinary,
		Env:          r.Env,
		ExtraArgs:    r.ExtraArgs,
		Network:      r.Network,
		PidsLimit:    r.PidsLimit,
		Memory:       r.Memory,
		CPUs:         r.CPUs,
	}
	return dr.Run(ctx, input, emit)
}
