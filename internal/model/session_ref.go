package model

// SessionRef identifies a session in an aggregated snapshot. Remote epochs
// prevent a request for old history from affecting a restarted source.
type SessionRef struct {
	SourceID    string `json:"source_id"`
	SourceEpoch string `json:"source_epoch,omitempty"`
	Provider    string `json:"provider"`
	SessionID   string `json:"session_id"`
}

func (s Session) Ref() SessionRef {
	return SessionRef{s.SourceID, s.SourceEpoch, s.Provider, s.SessionID}
}
