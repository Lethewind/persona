package secondopinion

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
)

type card struct {
	Kind   string                `json:"kind"`
	PlanID string                `json:"plan_id,omitempty"`
	TodoID string                `json:"todo_id,omitempty"`
	Lang   string                `json:"lang"`
	Result *wire.ReviewRunResult `json:"result,omitempty"`
}

func routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/modules/second-opinion/review", func(out http.ResponseWriter, req *http.Request) {
		var data card
		decoder := json.NewDecoder(http.MaxBytesReader(out, req.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&data) != nil || decoder.Decode(new(any)) != io.EOF {
			out.WriteHeader(http.StatusBadRequest)
			return
		}
		input := request{Kind: data.Kind, PlanID: data.PlanID, TodoID: data.TodoID}
		if !input.valid() {
			out.WriteHeader(http.StatusBadRequest)
			return
		}
		lang := language(data.Lang)
		out.Header().Set("Content-Type", "application/json")
		if data.Result == nil {
			_ = json.NewEncoder(out).Encode(map[string]any{"instructions": buildSystemPrompt(input.Kind, lang), "max_output_tokens": 16384})
			return
		}
		report, err := input.report(*data.Result, lang)
		if errors.Is(err, errUnusableReply) {
			out.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		if err != nil {
			out.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(out).Encode(report)
	})
	return mux
}
