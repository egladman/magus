package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/output"
	"github.com/egladman/magus/libs/scry/read"
	"github.com/egladman/magus/libs/scry/record"
)

func main() {
	command.Main(commands(read.Open))
}

func commands(open func() (read.Reader, error)) command.Command {
	var global string
	var all bool
	makeCommand := func(name, short, usage string, format *string) command.Command {
		return command.Command{
			Name: name, Short: short, Usage: usage, Effect: command.EffectRead,
			Flags: []command.Flag{{Name: "o", Kind: command.String, Default: "", Target: format, Doc: "Output format (text, json, jsonl, name, template=...)"}},
			Run: func(ctx context.Context, inv command.Invocation) error {
				style := *format
				if style == "" {
					style = global
				}
				opts, err := output.Parse(style)
				if err != nil || opts.Format == output.YAML {
					return errors.New("choose text, json, jsonl, name or template=...")
				}
				a := answer{
					Version: "scry.answer/v1alpha1", Kind: name, At: time.Now().UTC(),
					Platform: runtime.GOOS + "/" + runtime.GOARCH,
					Unread: []record.Unread{}, Next: "scry doctor",
				}
				err = a.lookup(ctx, inv.Args, all, open)
				if err != nil {
					a.Error = err.Error()
					a.Data = nil
				}
				if writeErr := a.write(inv.Stdout, opts); writeErr != nil {
					return writeErr
				}
				return err
			},
		}
	}
	root := makeCommand("scry", "Inspect machine memory or one process.", "scry [flags] [pid | command]", &global)
	ps := makeCommand("ps", "List visible processes by footprint. Arguments may contain sensitive text.", "scry ps [flags]", new(string))
	ps.Flags = append(ps.Flags, command.Flag{Name: "all", Kind: command.Bool, Default: false, Target: &all, Doc: "Include every visible process"})
	root.Children = []command.Command{
		ps,
		makeCommand("show", "Inspect one process.", "scry show [flags] <pid>", new(string)),
		makeCommand("explain", "Define footprint, resident or defaults.", "scry explain [flags] <word>", new(string)),
		makeCommand("doctor", "Check machine and process access.", "scry doctor [flags]", new(string)),
	}
	return root
}

type answer struct {
	Version  string          `json:"api_version"`
	Kind     string          `json:"kind"`
	Platform string          `json:"platform"`
	At       time.Time       `json:"at"`
	Data     any             `json:"data"`
	Unread   []record.Unread `json:"unread"`
	Elided   *elision        `json:"elided,omitempty"`
	Next     string          `json:"next"`
	Error    any             `json:"error"`
}

type elision struct {
	Shown int    `json:"shown"`
	Total int    `json:"total"`
	Next  string `json:"next"`
}

func (a answer) write(w io.Writer, opts output.Options) error {
	switch opts.Format {
	case output.JSONL:
		return json.NewEncoder(w).Encode(a)
	case output.JSON, output.Template:
		writer := output.Writer{Codec: output.Codec{Marshal: json.Marshal, Unmarshal: json.Unmarshal}}
		return writer.Write(w, opts, a)
	case output.Name, output.Text:
		if a.Error != nil {
			return nil
		}
		var b strings.Builder
		if opts.Format == output.Name {
			switch data := a.Data.(type) {
			case record.Listing:
				for _, p := range data.Rows {
					fmt.Fprintln(&b, p.ID.PID)
				}
			case record.Process:
				fmt.Fprintln(&b, data.ID.PID)
			default:
				fmt.Fprintln(&b, a.Kind)
			}
		} else {
			a.text(&b)
		}
		_, err := io.WriteString(w, b.String())
		return err
	default:
		return errors.New("unsupported output format")
	}
}

func (a answer) text(b *strings.Builder) {
	switch data := a.Data.(type) {
	case record.Machine:
		fmt.Fprintln(b, data.OS)
		for _, m := range data.Memory {
			fmt.Fprintf(b, "%s %d bytes (%s)\n", m.Measure, m.Bytes, m.Source)
		}
	case record.Rights:
		fmt.Fprintf(b, "machine %t  processes %t\n", data.Machine, data.Processes)
	case record.Process:
		processLine(b, data)
		fmt.Fprintf(b, "parent %d  started %s\n", data.PPID, data.ID.Started.Format(time.RFC3339Nano))
	case record.Listing:
		fmt.Fprintln(b, "Visible processes by footprint")
		for _, p := range data.Rows {
			processLine(b, p)
		}
	case string:
		fmt.Fprintln(b, data)
	}
	for _, u := range a.Unread {
		fmt.Fprintf(b, "unread %s (%s)\n", u.Field, u.Reason)
	}
	if a.Elided != nil {
		fmt.Fprintf(b, "showing %d of %d\n", a.Elided.Shown, a.Elided.Total)
	}
	fmt.Fprintln(b, "next", a.Next)
}

func processLine(b *strings.Builder, p record.Process) {
	footprint, resident := "footprint ?", "resident ?"
	for _, m := range p.Memory {
		label := m.Measure + " " + strconv.FormatUint(m.Bytes, 10) + " bytes"
		switch m.Measure {
		case "footprint", "footprint~":
			footprint = label
		case "resident":
			resident = label
		}
	}
	fmt.Fprintf(b, "%d  %s  %s  %q  %q\n", p.ID.PID, footprint, resident, p.Name, p.Command)
}
