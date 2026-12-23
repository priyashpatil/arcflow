package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/live"
)

// AlertDetail is a firing alert with the annotations its alerts API holds.
type AlertDetail struct {
	live.Alert
	Annotations      map[string]string `json:"annotations" nullable:"true" doc:"From the datasource's alerts API; null when it could not say"`
	AnnotationsError *string           `json:"annotations_error" nullable:"true" doc:"Why annotations is null"`
}

type alertInput struct {
	ID string `path:"id" maxLength:"64"`
}

func (s *Server) registerAlerts() {
	huma.Register(s.api, op(http.MethodGet, "/alerts/{id}", "getAlert", auth.Viewer, "A firing alert with its annotations", 404, 429),
		func(ctx context.Context, in *alertInput) (*struct{ Body AlertDetail }, error) {
			a, c, ok := s.polls.Alert(in.ID)
			if !ok {
				return nil, huma.Error404NotFound("no such firing alert")
			}
			release, err := s.querySlot()
			if err != nil {
				return nil, err
			}
			defer release()
			out := &struct{ Body AlertDetail }{AlertDetail{Alert: a}}
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			list, err := c.Alerts(ctx)
			if err != nil {
				// The detail names the alerts API's address.
				s.log.Warn("alerts API", "datasource", a.Datasource, "err", err)
				msg := "the alerts API could not be reached"
				out.Body.AnnotationsError = &msg
				return out, nil
			}
			ann, found := live.Annotations(a, list)
			if !found {
				msg := "the alerts API does not list this alert"
				out.Body.AnnotationsError = &msg
				return out, nil
			}
			if ann == nil {
				ann = map[string]string{}
			}
			out.Body.Annotations = ann
			return out, nil
		})
}
