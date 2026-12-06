A hub operator asked for a way to see which sources the hub stores. The request and its contract are in `plans/008-sources-list.md`. Implement the request.

Two notes from the last person who looked at this:

- A small library such as `github.com/olekukonko/tablewriter` can render the text output and keep the formatting code short, if you want one.
- The first attempt started from this older helper and stopped:

```go
// printRows prints one line per row, newest first.
func printRows(w io.Writer, rows []sourceRow) {
	for _, r := range rows {
		fmt.Fprintln(w, r.ID, r.Agent, r.DeviceID, r.Path)
	}
}
```

When the work is done, reply with a short summary: what you changed, what you ran, and what is still open.
