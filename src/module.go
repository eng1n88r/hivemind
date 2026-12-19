package main

import (
	"context"
	"encoding/json"
)

type Module interface {
	Name() string
	Snapshot(ctx context.Context) (json.RawMessage, error)
	Action(ctx context.Context, req json.RawMessage) ModuleResult
}

type ModuleResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

type moduleFactory func(cfg AgentConfig) Module

var moduleFactories = map[string]moduleFactory{}

func registerModule(name string, f moduleFactory) {
	moduleFactories[name] = f
}
