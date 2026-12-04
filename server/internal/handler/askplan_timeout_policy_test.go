package handler

import "testing"

// M-709: the ask edge accepts an opt-in auto_approve policy only when every
// question declares exactly one default (one for single-choice).
func TestValidateAskRequestTimeoutPolicy(t *testing.T) {
	options := func(defaults ...bool) []askOptionRequest {
		out := make([]askOptionRequest, 0, len(defaults))
		for i, isDefault := range defaults {
			label := "A"
			if i == 1 {
				label = "B"
			}
			out = append(out, askOptionRequest{Label: label, Default: isDefault})
		}
		return out
	}
	seconds := func(value int32) *int32 { return &value }

	cases := []struct {
		name    string
		action  string
		timeout *int32
		opts    []askOptionRequest
		wantErr bool
	}{
		{"default is wait", "", nil, options(false, false), false},
		{"wait keeps an optional default hint", "wait", nil, options(true, false), false},
		{"valid auto approve", "auto_approve", seconds(60), options(true, false), false},
		{"auto approve without a default", "auto_approve", nil, options(false, false), true},
		{"auto approve with two defaults on single choice", "auto_approve", nil, options(true, true), true},
		{"unknown timeout action", "sometimes", nil, options(false, false), true},
		{"timeout below the floor", "auto_approve", seconds(59), options(true, false), true},
		{"timeout above the ceiling", "auto_approve", seconds(86401), options(true, false), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := askRequest{
				TimeoutAction:  tc.action,
				TimeoutSeconds: tc.timeout,
				Questions:      []askQuestionRequest{{Prompt: "Pick one?", Options: tc.opts}},
			}
			err := validateAskRequest(req)
			if tc.wantErr && err == nil {
				t.Fatal("expected a validation error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}
