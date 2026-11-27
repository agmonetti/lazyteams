package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/agmonetti/lazyteams/internal/auth"
)

// Only fixed labels reach stderr; never include the error, URL, claims or candidate.
func graphDiagnostic(stage, reason string) {
	if eventMode || graphSequenceMode {
		fmt.Fprintf(os.Stderr, "graph_diagnostic stage=%s reason=%s\n", stage, reason)
	}
}

// Classify the validator's existing errors without changing its acceptance rules.
// Unknown errors fail closed as persistence errors, not guessed validation clauses.
func graphPersistenceDiagnosis(err error) (stage, reason string) {
	if !errors.Is(err, auth.ErrIncompatibleCredential) {
		return "persistence_error", "other"
	}
	prefix := auth.ErrIncompatibleCredential.Error()
	switch err.Error() {
	case prefix + ": graph request is not the official HTTPS endpoint":
		return "candidate_rejected", "request_origin"
	case prefix + ": graph token did not originate in Graph Explorer":
		return "candidate_rejected", "page_origin"
	case prefix + ": graph token has incompatible audience":
		return "candidate_rejected", "audience"
	case prefix + ": graph token has incompatible application":
		return "candidate_rejected", "application"
	case prefix + ": graph token lacks bootstrap permissions":
		return "candidate_rejected", "bootstrap_scopes"
	case prefix + ": graph token lacks chat permission":
		return "candidate_rejected", "chat_scope"
	case prefix + ": graph token has unknown account", prefix + ": graph token has unknown tenant", prefix + ": graph token has unknown application":
		return "candidate_rejected", "baseline_missing_identity"
	case prefix + " with the current credential":
		return "candidate_rejected", "baseline_metadata"
	case prefix + " metadata":
		return "persistence_error", "baseline_metadata"
	default:
		return "persistence_error", "other"
	}
}
