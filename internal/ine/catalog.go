package ine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

const coursePageSize = 100

// Course is an INE course as returned by the content API. Raw keeps the
// complete JSON object so it can be saved alongside the downloaded course.
type Course struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Slug          string          `json:"slug"`
	FilesUUIDs    []string        `json:"files_uuids"`
	Content       []Section       `json:"content"`
	LearningAreas []LearningArea  `json:"learning_areas"`
	Raw           json.RawMessage `json:"-"`
}

// Section is a top-level part of a course.
type Section struct {
	Name    string    `json:"name"`
	Content []Chapter `json:"content"`
}

// Chapter groups the items of a section.
type Chapter struct {
	Name    string `json:"name"`
	Content []Item `json:"content"`
}

// Item is a piece of course content: video, quiz, exercise, iframe (slides) or lab.
type Item struct {
	UUID        string `json:"uuid"`
	ContentType string `json:"content_type"`
}

// LearningArea is what the tool calls a category.
type LearningArea struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// FetchCourses returns the INE course catalogue. It reads path when the file
// exists, unless refresh is set; otherwise it fetches every page from the
// API and saves the result to path.
func (c *Client) FetchCourses(ctx context.Context, path string, refresh bool) ([]Course, error) {
	if !refresh {
		if _, err := os.Stat(path); err == nil {
			c.log.Warnf("%s already exists, not fetching the course list again.", path)
			c.log.Warnf("Use --refresh (or delete the file) if you want to fetch a fresh list!")
			return LoadCourses(path)
		}
	}

	c.log.Infof("Fetching course contents with pagination, this might take some time!")
	var all []json.RawMessage
	for page := 1; ; page++ {
		url := fmt.Sprintf("%s/api/v1/courses?page=%d&page_size=%d", c.ep.ContentAPI, page, coursePageSize)
		resp, err := c.do(ctx, request{url: url, auth: true})
		if err != nil {
			var se *StatusError
			if errors.As(err, &se) && se.Status == http.StatusNotFound && strings.Contains(string(se.Body), "Invalid page") {
				break
			}
			return nil, fmt.Errorf("fetching page %d of the course list: %w", page, err)
		}
		var p struct {
			Next    *string           `json:"next"`
			Results []json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal(resp.body, &p); err != nil {
			return nil, fmt.Errorf("parsing page %d of the course list: %w", page, err)
		}
		all = append(all, p.Results...)
		c.log.Infof("Fetched page %d with %d courses", page, len(p.Results))
		if p.Next == nil || *p.Next == "" || len(p.Results) == 0 {
			break
		}
	}
	if len(all) == 0 {
		return nil, errors.New("no course data was fetched")
	}

	data, err := json.MarshalIndent(all, "", "    ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(path, data); err != nil {
		return nil, err
	}
	c.log.Successf("Got the course contents, placing them in %s", path)
	c.log.Infof("Total number of courses: %d", len(all))
	return decodeCourses(data)
}

// LoadCourses reads a course list saved by FetchCourses.
func LoadCourses(path string) ([]Course, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	courses, err := decodeCourses(data)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w (delete it or use --refresh)", path, err)
	}
	return courses, nil
}

func decodeCourses(data []byte) ([]Course, error) {
	var raws []json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return nil, err
	}
	courses := make([]Course, 0, len(raws))
	for i, raw := range raws {
		var c Course
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, fmt.Errorf("course #%d: %w", i+1, err)
		}
		c.Raw = raw
		courses = append(courses, c)
	}
	return courses, nil
}

// Categories returns the distinct learning areas of courses in first-seen order.
func Categories(courses []Course) []LearningArea {
	seen := map[string]bool{}
	var out []LearningArea
	for _, c := range courses {
		for _, a := range c.LearningAreas {
			if !seen[a.ID] {
				seen[a.ID] = true
				out = append(out, a)
			}
		}
	}
	return out
}

// CoursesInCategory returns the courses that belong to the learning area id.
func CoursesInCategory(courses []Course, id string) []Course {
	var out []Course
	for _, c := range courses {
		for _, a := range c.LearningAreas {
			if a.ID == id {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// FindCourse returns the course with the given id.
func FindCourse(courses []Course, id string) (Course, bool) {
	for _, c := range courses {
		if c.ID == id {
			return c, true
		}
	}
	return Course{}, false
}
