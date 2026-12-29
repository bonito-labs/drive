package api

import (
	"context"
	"time"
)

// SteeringChange is a file or folder that agents and programs follow because of
// where it is, as somebody else left it.
type SteeringChange struct {
	Entry Entry     `json:"entry"` // its Actor is who changed it
	Time  time.Time `json:"time"`
}

// SteeringNews is what other people and their agents changed of those since the
// caller last looked, the newest first and each once.
type SteeringNews struct {
	Changes []SteeringChange `json:"changes"`
	More    bool             `json:"more,omitempty"` // there can be others, further back
	Seq     int64            `json:"seq"`            // for SawSteering
}

// MaxSteeringNews is how many changes a SteeringNews has at most.
const MaxSteeringNews = 100

// Steering is what a Drive can also do on a server that remembers what a person
// has seen. An agent, or a token for one folder, is refused.
type Steering interface {
	// SteeringNews begins counting on first use if no view has started it.
	SteeringNews(ctx context.Context) (SteeringNews, error)
	// SawSteering says that the person has seen those up to seq.
	SawSteering(ctx context.Context, seq int64) error
}

// SteeringStarter lets a partial view start counting at its listing without
// marking anything read for a person already following the drive.
type SteeringStarter interface {
	StartSteering(ctx context.Context, seq int64) error
}
