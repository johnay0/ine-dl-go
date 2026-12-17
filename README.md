# ine-dl (Go)

A Go rewrite of [Anon-Exploiter/ine-dl](https://github.com/Anon-Exploiter/ine-dl), the INE course downloader. It downloads
**videos (with English subtitles), slides, quizzes (with the correct answers), exercises, labs and course files** of the INE
courses your account can access.

It ships as a single static binary with no Python and no `aria2c` needed. It keeps the original's flags, `config.json` and
folder layout, so it picks up downloads made by the Python version where they left off.

## Install

**From source** (Go 1.26 or newer):

```bash
go install github.com/johnay0/ine-dl-go@latest     # installs the binary as "ine-dl-go"
# or
git clone https://github.com/johnay0/ine-dl-go && cd ine-dl-go
go build -o ine-dl .
```

**Docker:**

```bash
docker build -t ine-dl .
# run it from a directory that holds config.json; downloads land in the same directory
docker run --rm -it -v "$PWD:/data" ine-dl -lcc
```

Use `-it` so the tool can ask you to solve a captcha when INE wants one (see below).

## Configure

Copy `config.example.json` to `config.json` and fill in your INE e-mail and password:

```json
{
    "username": "you@example.com",
    "password": "your-password",
    "jwt_token": ""
}
```

The tool saves the session token in `jwt_token` and reuses it until it expires, so it doesn't log in on every run.
You can also set `INE_USERNAME` and `INE_PASSWORD` instead, which take precedence over the file. Credentials from the
environment are never written to disk; only the token is.

`config.json` is git-ignored. Keep it private.

## Usage

```text
Usage: ine-dl --all

Basic arguments (one or more):
  -l,    --log-output FILE              Logs output of the script (if required later)
  -lct,  --list-categories              List all categories
  -lcc,  --list-courses                 List all courses
  -lcct, --list-categories-courses ID   List all courses of a specific category UUID from -lct

Necessary arguments:
  -p,    --processes N                  Number of courses to download in parallel (default 2)
  -c,    --course ID[,ID...]            Download course(s) based on provided UUID from -lcc
  -ct,   --category ID                  Download whole category based on provided UUID from -lct
  -a,    --all                          Download all courses of all categories

Other options:
         --config FILE                  Credentials file (default "config.json")
  -o,    --output DIR                   Directory to download the courses into (default ".")
         --refresh                      Fetch a fresh course list instead of reusing all_courses_with_access.json
  -v,    --version                      Print the version and exit
  -h,    --help                         Show this help
```

Examples:

```bash
ine-dl -lct                              # list categories
ine-dl -lcct <category-uuid>             # list the courses of a category
ine-dl -lcc                              # list every course
ine-dl -c <course-uuid>                  # download one course
ine-dl -c <uuid1>,<uuid2> -p 2           # download several courses, two at a time
ine-dl -ct <category-uuid> -p 3          # download a whole category
ine-dl --all -o /mnt/ine -l ine.log      # download everything, logging to a file
```

The first run fetches the course catalogue (about 1,200 courses, 2-3 minutes) into `all_courses_with_access.json`.
Later runs reuse it; pass `--refresh` to fetch it again.

Every item is checked against your subscription when it is downloaded. Courses you can't access are reported as
"without access" and skipped.

## What you get

```text
<Course name>/
├── 01 - <Section>/
│   └── 01 - <Chapter>/
│       ├── 01 - <Video>.mp4                       # best quality available
│       ├── 01 - <Video>.vtt                       # English subtitles (WebVTT), when present
│       ├── 02 - <Video>_quiz_notsolved.txt        # quiz questions
│       ├── 02 - <Video>_quiz_solved.txt           # ... with the correct answers marked
│       ├── 03 - <slug>_exercise_<language>.html   # exercise description
│       ├── 04 - <Name>_slides/index.html          # slides, viewable offline
│       ├── 05 - <Lab>.html                        # lab description, tasks and solutions
│       └── 05 - <Lab>.json                        # complete lab metadata
├── <course files>.pdf / .zip
├── <course-slug>.json                             # complete course metadata
└── resume_file.txt                                # videos and quizzes already saved
```

## Captchas and the daily video limit

INE gates video downloads in two ways ([upstream issue #28](https://github.com/Anon-Exploiter/ine-dl/issues/28)):

* **HTTP 428 "Require User Interaction"**: INE wants a captcha solved. Open any course video on
  [my.ine.com](https://my.ine.com) in a browser, logged in with the same account, and solve the captcha. The captcha is
  tied to the account, so any device works: on a headless server, use your phone or laptop. Nothing needs pressing in the
  terminal: ine-dl keeps checking the API and resumes video downloads by itself as soon as the captcha is solved, and
  other content keeps downloading meanwhile. If nothing is solved within `--captcha-wait` (10 minutes by default, `0`
  waits forever), the remaining videos are skipped and the run ends.
  If you have a fresh captcha token (INE's web app sends one as the `recaptcha_token` parameter of its video API),
  pass it with `--recaptcha-token` and ine-dl sends it with each video request. A comma-separated list is tried in order.
* **HTTP 429**: the account reached INE's daily video limit. Remaining videos are skipped; run the same command another
  day to continue.

Videos and quizzes already saved are listed in `resume_file.txt` and skipped without calling the API, so re-running
a command never re-spends your daily video limit on finished videos.

## Notes

* **Quizzes:** INE reveals the answers only after an attempt is submitted, so ine-dl starts a quiz attempt and submits it
  unanswered, exactly like the Python version. These attempts appear in your INE quiz history (as failed attempts).
  Each quiz is attempted once; saved quizzes are skipped on later runs.
* **Labs** run on INE's cloud; only their descriptions, tasks and solutions are saved.
* **Learning paths and bootcamps** aren't supported directly; download their courses by UUID.
* **Interrupting:** Ctrl-C stops cleanly. Partial files are kept as `*.part` and resume on the next run. Press Ctrl-C
  twice to quit immediately.
* **Proxy:** the standard `HTTPS_PROXY` / `HTTP_PROXY` environment variables are honoured.

## Differences from the Python version

* No `aria2c`: downloads are resumable natively (`.part` files with HTTP range requests). A stalled download is
  aborted and resumed after 2 minutes without data.
* Bounded retries with backoff. The Python version retried by recursing forever, for example on HTTP 428 (issue #31).
* Captcha (428) and daily limit (429) are detected and explained instead of looping; a captcha resumes the run
  automatically, and `--recaptcha-token` can skip the browser step when a token is available.
* Slide decks are fetched eight files at a time, which takes seconds instead of minutes.
* File names are made safe: `/` becomes `_` everywhere, and so do the characters Windows forbids when running on
  Windows. Very long names are shortened.
* Quiz files are named after the quiz when INE gives no video file name, instead of crashing.
* Subtitles keep their real format: INE serves WebVTT, saved as `.vtt` (the Python version named them `.srt`).
* JW Player's audio-only rendition is never mistaken for the video.
* TLS certificates are verified.
* `-c` accepts several comma-separated course UUIDs, and an unknown UUID is reported instead of silently ignored.
* The exit code is non-zero when items failed (1) or the run was interrupted (130).

## Development

```bash
go vet ./...
go test -race ./...
```

The tests run the whole download flow against a fake INE server (`internal/ine/fake_test.go`), covering token
refresh, retries, captcha and rate-limit handling, resumable downloads and every content type.

## Credits

Based on [ine-dl](https://github.com/Anon-Exploiter/ine-dl) by Syed Umar Arfeen, which uses the API of INE's iOS
application. MIT licensed, like the original.

## Disclaimer

Use the tool in line with INE's terms of use. Don't exhaust their servers, and don't share downloaded courses. You use
it at your own risk; your account could be blocked for it.
