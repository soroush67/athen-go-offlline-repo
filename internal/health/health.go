package health

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"time"
)

type Status struct {
	Status string `json:"status"`
	Athens string `json:"athens"`
	DB     string `json:"db"`
}

func Check(db *sql.DB, athensURL string) Status {
	s := Status{Status: "ok", Athens: "ok", DB: "ok"}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		s.DB = fmt.Sprintf("error: %v", err)
		s.Status = "degraded"
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, athensURL+"/healthz", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.Athens = fmt.Sprintf("error: %v", err)
		s.Status = "degraded"
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			s.Athens = fmt.Sprintf("error: HTTP %d", resp.StatusCode)
			s.Status = "degraded"
		}
	}

	return s
}
