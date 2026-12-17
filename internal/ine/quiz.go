package ine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
)

type quizQuestion struct {
	Content string       `json:"_content"`
	Answers []quizAnswer `json:"answers"`
}

type quizAnswer struct {
	Content   string `json:"_content"`
	IsCorrect bool   `json:"is_correct"`
}

// quiz saves a quiz twice: without answers and with the correct answers
// marked. INE only reveals the answers once an attempt is submitted, so this
// starts an attempt and submits it unanswered, as the Python version did.
func (j *courseJob) quiz(ctx context.Context, id, dir, index string) error {
	if j.resume.has(id) {
		j.log.Infof("'%s' already downloaded -- skipping!", id)
		j.Stats.Skipped.Add(1)
		return nil
	}
	j.log.Infof("Fetching quiz '%s' from '%s'", id, j.course.Name)

	attemptsURL := j.c.ep.Quiz + "/api/v1/quizzes/" + url.PathEscape(id) + "/attempts"
	resp, err := j.c.do(ctx, request{method: http.MethodPost, url: attemptsURL + j.courseQuery(), auth: true})
	if err != nil {
		return err
	}
	// Decode twice: generically, to send the attempt back unchanged except for
	// the fields INE expects to change, and into a struct for the metadata.
	var attempt map[string]any
	dec := json.NewDecoder(bytes.NewReader(resp.body))
	dec.UseNumber()
	if err := dec.Decode(&attempt); err != nil {
		return fmt.Errorf("parsing quiz attempt: %w", err)
	}
	var meta struct {
		ID     json.Number `json:"id"`
		Source struct {
			Name     string `json:"name"`
			Metadata struct {
				VideoReference string `json:"video_reference"`
			} `json:"metadata"`
		} `json:"source"`
	}
	if err := json.Unmarshal(resp.body, &meta); err != nil {
		return fmt.Errorf("parsing quiz attempt: %w", err)
	}
	questions, ok := attempt["questions"].(map[string]any)
	if !ok || meta.ID == "" {
		return fmt.Errorf("unexpected quiz attempt%s", bodySnippet(resp.body))
	}

	base := filepath.Join(dir, index+" - "+quizTitle(meta.Source.Metadata.VideoReference, meta.Source.Name, id))
	notSolvedPath, solvedPath := base+"_quiz_notsolved.txt", base+"_quiz_solved.txt"
	if fileExists(notSolvedPath) {
		j.log.Warnf("The quiz file '%s' already exists!", notSolvedPath)
		j.Stats.Skipped.Add(1)
		return j.resume.add(id)
	}

	attempt["status"] = "finished"
	attempt["questions"] = questions["questions"]
	finishURL := attemptsURL + "/" + url.PathEscape(meta.ID.String()) + j.courseQuery()
	resp, err = j.c.do(ctx, request{method: http.MethodPut, url: finishURL, body: attempt, auth: true})
	if isStatus(err, http.StatusBadRequest) {
		return fmt.Errorf("the quiz attempt with id %s has already been made: %w", meta.ID, err)
	}
	if err != nil {
		return err
	}
	var result struct {
		Questions struct {
			Questions []quizQuestion `json:"questions"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(resp.body, &result); err != nil {
		return fmt.Errorf("parsing quiz result: %w", err)
	}

	j.log.Debugf("Got the quiz, writing into '%s'", base)
	if err := writeFileAtomic(notSolvedPath, []byte(formatQuiz(result.Questions.Questions, false))); err != nil {
		return err
	}
	if err := writeFileAtomic(solvedPath, []byte(formatQuiz(result.Questions.Questions, true))); err != nil {
		return err
	}
	j.Stats.Downloaded.Add(1)
	return j.resume.add(id)
}

// quizTitle names the quiz files after the video the quiz belongs to, like the
// Python version, or after the quiz itself when there is no such video.
func quizTitle(videoReference, name, id string) string {
	if file := path.Base(strings.TrimRight(stripQuery(videoReference), "/")); file != "." && file != "/" {
		for _, ext := range []string{".mp4", ".mov"} {
			if stem, ok := strings.CutSuffix(file, ext); ok && stem != "" {
				return sanitize(stem)
			}
		}
	}
	if name != "" {
		return sanitize(name)
	}
	return id
}

// formatQuiz renders questions as text, marking correct answers if showAnswers.
func formatQuiz(questions []quizQuestion, showAnswers bool) string {
	var b strings.Builder
	for _, q := range questions {
		fmt.Fprintf(&b, "[&] %s\n", q.Content)
		for _, a := range q.Answers {
			if showAnswers && a.IsCorrect {
				fmt.Fprintf(&b, "- %s -- Correct\n", a.Content)
			} else {
				fmt.Fprintf(&b, "- %s\n", a.Content)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}
