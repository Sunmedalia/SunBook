# Changelog

## 2.0.0

- Rewritten as a zero-dependency native Go binary using `sdk/go/sunbookplugin`.
- Uses Go `context.WithCancel` + `net/http` for race-free immediate cancellation of superseded requests.
