package agent

// SupplementModeNotice marks a message the daemon itself sends into a live turn
// (the M-1192 run lease notice). It is steered like any other message, but a
// backend parked on a question for a person must refuse it rather than take it
// as the answer.
const SupplementModeNotice = "notice"
