package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/output"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/scry/read"
	"github.com/egladman/magus/libs/scry/record"
)

func main() {
	command.Main(commands(func() (read.Reader, error) { return read.Open() }, os.Getenv))
}

func commands(open func() (read.Reader, error), getenv func(string) string) command.Command {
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
				a := answer{Answer: record.Answer{
					Version: record.AnswerVersion, Kind: name, At: time.Now().UTC(),
					Platform: runtime.GOOS + "/" + runtime.GOARCH,
					Unread:   []record.Unread{}, Next: next("scry doctor"),
				}}
				err = a.lookup(ctx, inv.Args, all, open, getenv)
				if err != nil {
					a.Error = &record.Error{Message: err.Error()}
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
		makeCommand("doctor", "Check machine, process and engine access.", "scry doctor [flags]", new(string)),
	}
	return root
}

type answer struct {
	record.Answer
}

func next(command string) []record.Next {
	return []record.Next{{Command: command}}
}

func (a answer) write(w io.Writer, opts output.Options) error {
	switch opts.Format {
	case output.JSONL:
		return json.NewEncoder(w).Encode(a.Answer)
	case output.JSON, output.Template:
		writer := output.Writer{Codec: output.Codec{Marshal: json.Marshal, Unmarshal: json.Unmarshal}}
		return writer.Write(w, opts, a.Answer)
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
	case output.YAML:
		return errors.New("choose text, json, jsonl, name or template=...")
	}
	return fmt.Errorf("unsupported output format %q", opts.Format)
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
	for _, n := range a.Next {
		fmt.Fprintln(b, "next", n.Command)
	}
}

func processLine(b *strings.Builder, p record.Process) {
	footprint, resident := "footprint ?", "resident ?"
	for _, m := range p.Memory {
		label := string(m.Measure) + " " + strconv.FormatUint(m.Bytes, 10) + " bytes"
		switch m.Measure {
		case record.MeasureFootprint, record.MeasureFootprintEstimate:
			footprint = label
		case record.MeasureResident:
			resident = label
		case record.MeasureAvailable, record.MeasureGroupCurrent, record.MeasureGroupMax, record.MeasureTotal:
			// Machine measures never sit on a process.
		}
	}
	fmt.Fprintf(b, "%d  %s  %s  %q  %q\n", p.ID.PID, footprint, resident, p.Name, strings.Join(p.Args, " "))
}
