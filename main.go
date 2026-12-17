// Command ine-dl downloads INE courses: videos with subtitles, slides, quizzes
// (with their answers), exercises, labs and course files.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/johnay0/ine-dl-go/internal/ine"
	"github.com/johnay0/ine-dl-go/internal/logx"
	"golang.org/x/term"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// coursesFile caches the course catalogue, as in the Python version.
const coursesFile = "all_courses_with_access.json"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type options struct {
	logFile             string
	listCategories      bool
	listCourses         bool
	listCategoryCourses string
	processes           int
	course              string
	category            string
	all                 bool
	config              string
	output              string
	videoSource         string
	recaptchaToken      string
	captchaWait         time.Duration
	refresh             bool
	version             bool
}

func (o options) hasAction() bool {
	return o.all || o.listCategories || o.listCourses || o.listCategoryCourses != "" || o.course != "" || o.category != ""
}

func parseFlags(args []string, stderr io.Writer, color bool) (options, *flag.FlagSet, error) {
	var o options
	fs := flag.NewFlagSet("ine-dl", flag.ContinueOnError)
	fs.SetOutput(stderr)
	str := func(p *string, short, long, def string) {
		fs.StringVar(p, short, def, "")
		fs.StringVar(p, long, def, "")
	}
	boolean := func(p *bool, short, long string) {
		fs.BoolVar(p, short, false, "")
		fs.BoolVar(p, long, false, "")
	}
	str(&o.logFile, "l", "log-output", "")
	boolean(&o.listCategories, "lct", "list-categories")
	boolean(&o.listCourses, "lcc", "list-courses")
	str(&o.listCategoryCourses, "lcct", "list-categories-courses", "")
	fs.IntVar(&o.processes, "p", 2, "")
	fs.IntVar(&o.processes, "processes", 2, "")
	str(&o.course, "c", "course", "")
	str(&o.category, "ct", "category", "")
	boolean(&o.all, "a", "all")
	fs.StringVar(&o.config, "config", "config.json", "")
	str(&o.output, "o", "output", ".")
	fs.StringVar(&o.videoSource, "video-source", "auto", "")
	fs.StringVar(&o.recaptchaToken, "recaptcha-token", "", "")
	fs.DurationVar(&o.captchaWait, "captcha-wait", 10*time.Minute, "")
	fs.BoolVar(&o.refresh, "refresh", false, "")
	boolean(&o.version, "v", "version")
	fs.Usage = func() { printUsage(stderr, color) }

	if err := fs.Parse(args); err != nil {
		return o, fs, err
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument: %s\n", fs.Arg(0))
		fs.Usage()
		return o, fs, errors.New("unexpected argument")
	}
	if o.processes < 1 {
		fmt.Fprintln(stderr, "-p/--processes must be at least 1")
		return o, fs, errors.New("invalid processes")
	}
	if _, err := ine.ParseVideoSource(o.videoSource); err != nil {
		fmt.Fprintln(stderr, err)
		return o, fs, err
	}
	return o, fs, nil
}

func printUsage(w io.Writer, color bool) {
	c := func(code, s string) string {
		if !color {
			return s
		}
		return code + s + "\033[0m"
	}
	fmt.Fprintf(w, `%s

%s
  -l,    --log-output FILE              Logs output of the script (if required later)
  -lct,  --list-categories              List all categories
  -lcc,  --list-courses                 List all courses
  -lcct, --list-categories-courses ID   List all courses of a specific category UUID from -lct

%s
  -p,    --processes N                  Number of courses to download in parallel (default 2)
  -c,    --course ID[,ID...]            Download course(s) based on provided UUID from -lcc
  -ct,   --category ID                  Download whole category based on provided UUID from -lct
  -a,    --all                          Download all courses of all categories

%s
         --config FILE                  Credentials file (default "config.json")
  -o,    --output DIR                   Directory to download the courses into (default ".")
         --video-source MODE            Where video playlists come from: auto (default), jwp or ine
         --recaptcha-token TOKEN        Token from INE's captcha (comma-separated list to try several)
         --captcha-wait DURATION        How long to wait for a captcha to be solved (default 10m, 0 forever)
         --refresh                      Fetch a fresh course list instead of reusing %s
  -v,    --version                      Print the version and exit
  -h,    --help                         Show this help

Credentials come from config.json, or from the INE_USERNAME and INE_PASSWORD
environment variables, which take precedence.
`,
		c("\033[1;37m", "Usage: ")+c("\033[34m", "ine-dl --all"),
		c("\033[36m", "Basic arguments (one or more):"),
		c("\033[33m", "Necessary arguments:"),
		c("\033[35m", "Other options:"),
		coursesFile)
}

func printBanner(w io.Writer, color bool) {
	lines := []string{
		"██╗███╗   ██╗███████╗    ██████╗ ██╗     ",
		"██║████╗  ██║██╔════╝    ██╔══██╗██║     ",
		"██║██╔██╗ ██║█████╗█████╗██║  ██║██║     ",
		"██║██║╚██╗██║██╔══╝╚════╝██║  ██║██║     ",
		"██║██║ ╚████║███████╗    ██████╔╝███████╗",
		"╚═╝╚═╝  ╚═══╝╚══════╝    ╚═════╝ ╚══════╝",
	}
	colors := []string{"\033[36m", "\033[36m", "\033[33m", "\033[33m", "\033[34m", "\033[34m"}
	fmt.Fprintln(w)
	for i, l := range lines {
		if color {
			fmt.Fprintf(w, "%s%s\033[0m\n", colors[i], l)
		} else {
			fmt.Fprintln(w, l)
		}
	}
	fmt.Fprintln(w)
}

func run(args []string, stdout, stderr io.Writer) int {
	color := useColor()
	opts, fs, err := parseFlags(args, stderr, color)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	if opts.version {
		fmt.Fprintln(stdout, "ine-dl", version)
		return 0
	}
	printBanner(stdout, color)
	if !opts.hasAction() {
		fs.Usage()
		return 0
	}

	log := logx.New(stdout, color)
	videoSource, _ := ine.ParseVideoSource(opts.videoSource) // validated by parseFlags
	if opts.logFile != "" {
		f, err := os.OpenFile(opts.logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			log.Errorf("Could not open the log file: %v", err)
			return 1
		}
		defer f.Close()
		log.SetFile(f)
	}

	ctx, stop := signalContext(log)
	defer stop()

	code := execute(ctx, opts, videoSource, log)
	if ctx.Err() != nil {
		return 130
	}
	return code
}

func execute(ctx context.Context, opts options, videoSource ine.VideoSource, log *logx.Logger) int {
	fileCfg, err := ine.LoadConfig(opts.config)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Errorf("%v", err)
		return 1
	}
	creds := ine.Credentials{Username: fileCfg.Username, Password: fileCfg.Password}
	if v := os.Getenv("INE_USERNAME"); v != "" {
		creds.Username = v
	}
	if v := os.Getenv("INE_PASSWORD"); v != "" {
		creds.Password = v
	}
	if creds.Username == "" || creds.Password == "" {
		log.Errorf("No credentials were entered in %s (see config.example.json), and INE_USERNAME/INE_PASSWORD are not set", opts.config)
		return 1
	}

	var saveMu sync.Mutex
	client := ine.NewClient(ine.Options{
		Credentials:    creds,
		Token:          fileCfg.JWTToken,
		Logger:         log,
		VideoSource:    videoSource,
		RecaptchaToken: opts.recaptchaToken,
		CaptchaWait:    opts.captchaWait,
		SaveToken: func(token string) error {
			// Keep whatever the file holds and only update the token, so
			// credentials given in the environment are never written to disk.
			saveMu.Lock()
			defer saveMu.Unlock()
			fileCfg.JWTToken = token
			return ine.SaveConfig(opts.config, fileCfg)
		},
	})

	if err := client.Login(ctx); err != nil {
		if ctx.Err() == nil {
			log.Errorf("%v", err)
		}
		return 1
	}

	courses, err := client.FetchCourses(ctx, coursesFile, opts.refresh)
	if err != nil {
		if ctx.Err() == nil {
			log.Errorf("Could not get the course list: %v", err)
		}
		return 1
	}

	d := ine.NewDownloader(client, opts.output)
	switch {
	case opts.all:
		listCategories(log, courses)
		listCourses(log, courses)
		_ = d.DownloadCourses(ctx, courses, opts.processes)
	case opts.listCategories:
		listCategories(log, courses)
		return 0
	case opts.listCourses:
		listCourses(log, courses)
		return 0
	case opts.listCategoryCourses != "":
		categoryCourses(log, courses, opts.listCategoryCourses)
		return 0
	case opts.course != "":
		var selected []ine.Course
		seen := map[string]bool{}
		for _, id := range strings.Split(opts.course, ",") {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			c, ok := ine.FindCourse(courses, id)
			if !ok {
				log.Errorf("No course with the UUID '%s' in %s (list them with -lcc, or use --refresh to update the list)", id, coursesFile)
				return 1
			}
			selected = append(selected, c)
		}
		_ = d.DownloadCourses(ctx, selected, opts.processes)
	case opts.category != "":
		_ = d.DownloadCourses(ctx, categoryCourses(log, courses, opts.category), opts.processes)
	}
	return summarize(log, d)
}

func listCategories(log *logx.Logger, courses []ine.Course) {
	log.Infof("Fetching course categories from the course files")
	cats := ine.Categories(courses)
	for _, c := range cats {
		log.Debugf("%s | %s", c.ID, c.Name)
	}
	log.Infof("Total number of categories: %d", len(cats))
}

func listCourses(log *logx.Logger, courses []ine.Course) {
	log.Infof("Fetching courses from the course files")
	for _, c := range courses {
		log.Debugf("%s | %s", c.ID, c.Name)
	}
	log.Infof("Total number of courses: %d", len(courses))
}

func categoryCourses(log *logx.Logger, courses []ine.Course, id string) []ine.Course {
	log.Infof("Fetching all courses from the category: '%s'", id)
	in := ine.CoursesInCategory(courses, id)
	for _, c := range in {
		log.Debugf("%s | %s", c.ID, c.Name)
	}
	log.Infof("Total number of courses: %d", len(in))
	return in
}

// summarize logs the totals of a download run and returns the exit code.
func summarize(log *logx.Logger, d *ine.Downloader) int {
	s := &d.Stats
	log.Infof("Done: %d downloaded, %d already present, %d without access, %d videos skipped, %d failed",
		s.Downloaded.Load(), s.Skipped.Load(), s.NoAccess.Load(), s.Blocked.Load(), s.Failed.Load())
	if err := d.VideoBlockReason(); err != nil {
		log.Warnf("Some videos were skipped: %v. Run the same command again to pick up where it stopped.", err)
	}
	if s.Failed.Load() > 0 {
		return 1
	}
	return 0
}

// signalContext is cancelled by the first Ctrl-C; a second one exits at once.
func signalContext(log *logx.Logger) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		if _, ok := <-sig; !ok {
			return
		}
		log.Warnf("Interrupted -- stopping. Partial downloads are kept and resume next time; press Ctrl-C again to quit now.")
		cancel()
		if _, ok := <-sig; ok {
			os.Exit(130)
		}
	}()
	return ctx, func() {
		signal.Stop(sig)
		close(sig)
		cancel()
	}
}

func useColor() bool {
	return os.Getenv("NO_COLOR") == "" && isTerminal(os.Stdout)
}

func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}
