package ine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

// lab saves a lab's JSON and its HTML instructions. The lab environment itself
// runs on INE's cloud and can't be downloaded.
func (j *courseJob) lab(ctx context.Context, id, dir, index string) error {
	j.log.Infof("Fetching lab '%s' from '%s'", id, j.course.Name)
	resp, err := j.c.do(ctx, request{url: j.c.ep.ContentAPI + "/api/v1/labs/" + url.PathEscape(id), auth: true})
	if isStatus(err, http.StatusNotFound) {
		return errors.New("the lab doesn't exist (HTTP 404)")
	}
	if err != nil {
		return err
	}
	var lab struct {
		Name            string `json:"name"`
		DescriptionHTML string `json:"description_html"`
		TasksHTML       string `json:"tasks_html"`
		SolutionsHTML   string `json:"solutions_html"`
	}
	if err := json.Unmarshal(resp.body, &lab); err != nil {
		return fmt.Errorf("parsing lab: %w", err)
	}
	if lab.Name == "" {
		lab.Name = id
	}
	base := filepath.Join(dir, index+" - "+sanitize(lab.Name))
	jsonPath, htmlPath := base+".json", base+".html"

	saved := false
	if fileExists(jsonPath) {
		j.log.Warnf("The lab file %s already exists!", jsonPath)
	} else {
		j.log.Debugf("Writing the lab file into '%s'", jsonPath)
		if err := writeJSON(jsonPath, resp.body); err != nil {
			return err
		}
		saved = true
	}

	var parts []string
	for _, p := range []string{lab.DescriptionHTML, lab.TasksHTML, lab.SolutionsHTML} {
		if strings.TrimSpace(p) != "" {
			parts = append(parts, p)
		}
	}
	switch {
	case len(parts) == 0:
		j.log.Debugf("The lab '%s' has no HTML content, saved its JSON only", lab.Name)
	case fileExists(htmlPath):
		j.log.Warnf("The lab file %s already exists!", htmlPath)
	default:
		j.log.Debugf("Writing the lab file into '%s'", htmlPath)
		if err := writeFileAtomic(htmlPath, []byte(strings.Join(parts, "\n"))); err != nil {
			return err
		}
		saved = true
	}

	if saved {
		j.Stats.Downloaded.Add(1)
	} else {
		j.Stats.Skipped.Add(1)
	}
	return nil
}
