# Contributing to LessonRelay

Thanks for helping teachers share lessons locally. The current release focuses on reliable PDF sharing and teacher lesson management; please discuss larger features in an issue before starting work.

## Development

1. Install Go 1.22 or newer.
2. Clone the repository and run `go mod download` while online.
3. Run `go test ./...` before opening a pull request.
4. Manually check teacher and phone flows when changing networking, QR codes, uploads, or downloads. The README has an internet-free hotspot test.

Keep changes focused and explain the behavior you tested in your pull request. Do not commit the `data/` directory or real student materials. By contributing, you agree that your contribution is licensed under the project's MIT License.

## Issues

Include your operating system, Go version, the startup command, what happened, and what you expected. Remove private lesson titles, PDFs, and share URLs from logs or screenshots before posting.
