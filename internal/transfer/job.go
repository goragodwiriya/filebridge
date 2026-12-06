// Package transfer queues and runs copy/move jobs between any two sites.
//
// Everything runs in one process: every worker draws on the connection lanes
// of the session pool instead of handshaking on its own.
package transfer

import (
	"path"
	"sync"
	"time"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// Job states, as the page knows them.
const (
	Queued    = "queued"
	Scanning  = "scanning"
	Running   = "running"
	Done      = "done"
	Error     = "error"
	Cancelled = "cancelled"
)

// LogLine is one entry of a job's log.
type LogLine struct {
	Time    int64  `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

// Job is a queued transfer; its JSON is what transfer.list has always sent.
type Job struct {
	ID             string    `json:"id"`
	User           string    `json:"user"`
	Mode           string    `json:"mode"`
	Conflict       string    `json:"conflict"`
	SourceSite     string    `json:"sourceSite"`
	SourceSiteName string    `json:"sourceSiteName"`
	SourcePaths    []string  `json:"sourcePaths"`
	SourceBase     string    `json:"sourceBase"`
	TargetSite     string    `json:"targetSite"`
	TargetSiteName string    `json:"targetSiteName"`
	TargetPath     string    `json:"targetPath"`
	Status         string    `json:"status"`
	FilesTotal     int64     `json:"filesTotal"`
	FilesDone      int64     `json:"filesDone"`
	FilesSkipped   int64     `json:"filesSkipped"`
	BytesTotal     int64     `json:"bytesTotal"`
	BytesDone      int64     `json:"bytesDone"`
	Current        string    `json:"current"`
	CurrentBytes   int64     `json:"currentBytes"`
	CurrentTotal   int64     `json:"currentTotal"`
	Speed          float64   `json:"speed"`
	Eta            int64     `json:"eta"`
	Error          string    `json:"error"`
	Log            []LogLine `json:"log"`
	Spawned        bool      `json:"spawned"`
	Lang           string    `json:"lang"`
	CreatedAt      int64     `json:"createdAt"`
	StartedAt      int64     `json:"startedAt"`
	FinishedAt     int64     `json:"finishedAt"`

	mu     sync.Mutex
	cancel func()
}

// Finished reports a terminal state.
func (j *Job) Finished() bool {
	return j.Status == Done || j.Status == Error || j.Status == Cancelled
}

func (j *Job) note(message, level string) {
	j.Log = append(j.Log, LogLine{Time: time.Now().Unix(), Level: level, Message: message})
	if len(j.Log) > 200 {
		j.Log = j.Log[len(j.Log)-200:]
	}
}

// Note appends to the log under the job's lock.
func (j *Job) Note(message, level string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.note(message, level)
}

func (j *Job) t(key string, vars ...map[string]any) string {
	return i18n.TIn(j.Lang, key, vars...)
}

func (j *Job) percent() float64 {
	if j.BytesTotal > 0 {
		p := float64(j.BytesDone) / float64(j.BytesTotal) * 100
		if p > 100 {
			p = 100
		}
		return float64(int(p*10)) / 10
	}
	if j.FilesTotal > 0 {
		return float64(int(float64(j.FilesDone)/float64(j.FilesTotal)*1000)) / 10
	}
	return 0
}

// Client is the snapshot the page renders (Job::toClient()).
func (j *Job) Client() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	title := ""
	if len(j.SourcePaths) == 1 {
		title = path.Base(j.SourcePaths[0])
	} else {
		title = j.t("job.items", map[string]any{"count": len(j.SourcePaths)})
	}
	log := make([]LogLine, len(j.Log))
	copy(log, j.Log)
	return map[string]any{
		"id": j.ID, "user": j.User, "mode": j.Mode, "conflict": j.Conflict,
		"sourceSite": j.SourceSite, "sourceSiteName": j.SourceSiteName,
		"sourcePaths": j.SourcePaths, "sourceBase": j.SourceBase,
		"targetSite": j.TargetSite, "targetSiteName": j.TargetSiteName,
		"targetPath": j.TargetPath, "status": j.Status,
		"filesTotal": j.FilesTotal, "filesDone": j.FilesDone, "filesSkipped": j.FilesSkipped,
		"bytesTotal": j.BytesTotal, "bytesDone": j.BytesDone,
		"current": j.Current, "currentBytes": j.CurrentBytes, "currentTotal": j.CurrentTotal,
		"speed": j.Speed, "eta": j.Eta, "error": j.Error, "log": log,
		"spawned": true, "lang": j.Lang,
		"createdAt": j.CreatedAt, "startedAt": j.StartedAt, "finishedAt": j.FinishedAt,
		"percent": j.percent(), "title": title,
	}
}
