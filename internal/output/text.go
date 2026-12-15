// Package output writes a report as lines of text or as JSON.
package output

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/guettli/kuberes/internal/scan"
)

// Columns of the text output.
var Columns = []string{
	"NAMESPACE", "WORKLOAD", "CONTAINER", "PODS",
	"CPU_REQ", "CPU_REC", "CPU_LIM", "CPU_USE",
	"MEM_REQ", "MEM_REC", "MEM_LIM", "MEM_USE",
}

// Text writes one line per container, the columns aligned with spaces. No
// field contains a space, so awk '{print $5}' works. "-" is an unset or
// unknown value. CPU_REC is the recommended CPU request (no
// CPU limit is recommended), MEM_REC the recommended memory request and
// limit.
func Text(w io.Writer, report *scan.Report, noHeaders bool) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	writeLine := func(fields []string) error {
		_, err := fmt.Fprintln(tw, strings.Join(fields, "\t"))

		return err //nolint:wrapcheck // the caller adds the context.
	}

	if !noHeaders {
		err := writeLine(Columns)
		if err != nil {
			return fmt.Errorf("writing header: %w", err)
		}
	}

	for i := range report.Workloads {
		wl := &report.Workloads[i]
		for j := range wl.Containers {
			c := &wl.Containers[j]

			fields := []string{
				wl.Namespace, wl.Ref(), c.Name, strconv.Itoa(len(wl.Pods)),
				scan.FormatCPU(c.Requests.CPU), scan.FormatCPU(c.RecommendedRequests.CPU),
				scan.FormatCPU(c.Limits.CPU), scan.FormatCPU(c.Usage.CPU),
				scan.FormatMemory(c.Requests.Memory), scan.FormatMemory(c.RecommendedRequests.Memory),
				scan.FormatMemory(c.Limits.Memory), scan.FormatMemory(c.Usage.Memory),
			}

			err := writeLine(fields)
			if err != nil {
				return fmt.Errorf("writing line: %w", err)
			}
		}
	}

	err := tw.Flush()
	if err != nil {
		return fmt.Errorf("writing lines: %w", err)
	}

	return nil
}

// JSON writes the report as indented JSON.
func JSON(w io.Writer, report *scan.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	err := enc.Encode(report)
	if err != nil {
		return fmt.Errorf("writing JSON: %w", err)
	}

	return nil
}
