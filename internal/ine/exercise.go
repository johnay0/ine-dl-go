package ine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
)

// exercise saves the HTML description of a coding exercise.
func (j *courseJob) exercise(ctx context.Context, id, dir, index string) error {
	j.log.Infof("Fetching exercise '%s' from '%s'", id, j.course.Name)
	resp, err := j.c.do(ctx, request{url: j.c.ep.Exercise + "/api/v1/exercises?page_size=none&ids=" + url.QueryEscape(id), auth: true})
	if err != nil {
		return err
	}
	var list []struct {
		Slug            string  `json:"slug"`
		Language        *string `json:"language"`
		DescriptionHTML string  `json:"description_html"`
	}
	if err := json.Unmarshal(resp.body, &list); err != nil {
		return fmt.Errorf("parsing exercise: %w", err)
	}
	if len(list) == 0 {
		return errors.New("the exercise was not found")
	}
	ex := list[0]
	if ex.Slug == "" {
		ex.Slug = id
	}
	lang := "None" // what the Python version wrote for a missing language
	if ex.Language != nil && *ex.Language != "" {
		lang = *ex.Language
	}

	dest := filepath.Join(dir, fmt.Sprintf("%s - %s_exercise_%s.html", index, sanitize(ex.Slug), sanitize(lang)))
	if fileExists(dest) {
		j.log.Warnf("The exercise file '%s' already exists!", dest)
		j.Stats.Skipped.Add(1)
		return nil
	}
	j.log.Debugf("Writing the exercise into '%s'", dest)
	if err := writeFileAtomic(dest, []byte(ex.DescriptionHTML)); err != nil {
		return err
	}
	j.Stats.Downloaded.Add(1)
	return nil
}
