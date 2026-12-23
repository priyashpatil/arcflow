package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/live"
	"github.com/priyashpatil/arcflow/internal/promql"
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
	huma.Register(s.api, op(http.MethodGet, "/alerts", "listAlerts", auth.Viewer, "Every firing alert with its annotations", 429),
		func(ctx context.Context, _ *struct{}) (*struct{ Body Page[AlertDetail] }, error) {
			release, err := s.querySlot()
			if err != nil {
				return nil, err
			}
			defer release()
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			out := &struct{ Body Page[AlertDetail] }{Body: Page[AlertDetail]{Items: []AlertDetail{}}}
			// One alerts API call per datasource covers all its alerts.
			for _, f := range s.polls.Firing() {
				list, err := f.Client.Alerts(ctx)
				for _, a := range f.Alerts {
					out.Body.Items = append(out.Body.Items, s.withAnnotations(a, list, err))
				}
			}
			return out, nil
		})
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
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			list, err := c.Alerts(ctx)
			return &struct{ Body AlertDetail }{s.withAnnotations(a, list, err)}, nil
		})
}

// withAnnotations finds a firing alert's annotations in its alerts API's
// answer, or says why it can't.
func (s *Server) withAnnotations(a live.Alert, list []promql.ActiveAlert, err error) AlertDetail {
	out := AlertDetail{Alert: a}
	if err != nil {
		// The detail names the alerts API's address.
		s.log.Warn("alerts API", "datasource", a.Datasource, "err", err)
		msg := "the alerts API could not be reached"
		out.AnnotationsError = &msg
		return out
	}
	ann, found := live.Annotations(a, list)
	if !found {
		msg := "the alerts API does not list this alert"
		out.AnnotationsError = &msg
		return out
	}
	if ann == nil {
		ann = map[string]string{}
	}
	out.Annotations = ann
	return out
}
