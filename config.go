package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	defaultPollSeconds = 60 // Sony does not document limits; do not hammer
	minPollSeconds     = 30
	maxPollSeconds     = 3600
)

// config is the plugin configuration (plugin/schema.json), defaults applied.
type config struct{ PollSeconds int }

func parseConfig(raw json.RawMessage) (config, error) {
	var in struct {
		PollSeconds *int `json:"poll_seconds"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return config{}, errors.New("configuration is not a JSON object of the expected shape")
		}
	}
	c := config{PollSeconds: defaultPollSeconds}
	if p := in.PollSeconds; p != nil {
		if *p < minPollSeconds || *p > maxPollSeconds {
			return config{}, fmt.Errorf("configuration: poll_seconds must be between %d and %d", minPollSeconds, maxPollSeconds)
		}
		c.PollSeconds = *p
	}
	return c, nil
}

func (c config) pollEvery() time.Duration { return time.Duration(c.PollSeconds) * time.Second }
