# LessonRelay

LessonRelay shares lesson PDFs from a teacher's laptop to students' phones on the same Wi-Fi. The app, QR generation, pages, and downloads run locally; the router needs no internet connection. No accounts or phone app are needed.

## Start

Install Go 1.22 or newer, then clone and run:

```sh
git clone git@github.com:kyiithelord/LessonRelay.git
cd LessonRelay
go mod download
go run .
```

The first run downloads Go modules, so install dependencies while online (`go mod download`). **After dependencies are installed, runtime requires no internet.** Open the teacher dashboard at **http://localhost:8080/**. Upload a PDF and share the resulting QR code or local URL. Student pages are served on port 8081.

Data is stored in `./data/` (`lessons.db` and `pdfs/`). Keep this directory to preserve lessons across restarts. It is ignored by Git. PDF files are saved under generated names, and each share link uses a random 192-bit ID. Anyone with the local link can download the lesson; use a trusted Wi-Fi network.

Options:

```sh
go run . -teacher-port 8080 -student-port 8081 -lan-ip 192.168.1.42 -data-dir ./data -max-mb 25
```

`-lan-ip` selects the address embedded in the QR code and shown on the teacher page. By default, LessonRelay chooses an active non-loopback IPv4 address. On a laptop with multiple network interfaces, set `-lan-ip` to the laptop's Wi-Fi IPv4 address. It will never accept localhost as a share address. The teacher listener binds only to `127.0.0.1`; the student listener binds to all interfaces. Make sure the student port is allowed by your firewall.

## Test

```sh
go test ./...
```

Manual phone test:

1. Connect the laptop and phone to the same Wi-Fi. Start LessonRelay on the laptop and open http://localhost:8080/.
2. Upload a lesson PDF. Scan its QR code with the phone camera, open the page, and download the PDF.
3. Disconnect the router from the internet **while keeping Wi-Fi running**. Turn off mobile data on the phone. Scan the QR code again and download the PDF. If you cannot access the router, create a laptop Wi-Fi hotspot without an upstream internet connection, connect the phone to it, and restart LessonRelay with `-lan-ip` set to the hotspot IPv4 address before scanning the new QR code.
4. Disconnect the phone from Wi-Fi and confirm the saved PDF still opens.
5. On the teacher page, rename a test lesson and confirm the student page and downloaded filename use the new title. Turn sharing off and confirm the old link returns 404; turn it on and confirm the link works again. Delete the test lesson and confirm the link and PDF are unavailable.

If the QR link cannot be reached, check that the displayed LAN IP matches the laptop's Wi-Fi address and use `-lan-ip` if necessary. Allow inbound TCP on the student port (default 8081) in the laptop firewall. Some guest Wi-Fi networks enable **client isolation**, which prevents devices from connecting to one another; disable it in the router or use a regular/private Wi-Fi network. Verify both devices are on the same local network.

The teacher dashboard can search lessons. Open a lesson to rename it, turn sharing off or on, or permanently delete the lesson and its PDF. Turning sharing off makes the student page and download unavailable while keeping the PDF on the laptop. Downloaded PDFs use the lesson title as their filename. Existing v0.1 data is upgraded automatically.

v0.2 focuses on PDF sharing and teacher lesson management. Quizzes and CSV exports are planned for a later release.

## Vercel deployment

This repository also includes a Vercel Go configuration. Deploy from the repository root with the **Go** framework preset. The deployed commit must include `main.go`, `vercel.json`, `.vercelignore`, and the `templates/` and `static/` directories. Vercel sets `PORT`; the app then serves teacher and student routes on that port.

If the site shows `500 FUNCTION_INVOCATION_FAILED`, check the deployment's Runtime Logs and confirm which Git commit and production branch Vercel deployed. Local edits do not reach a Git-connected deployment until they are committed and pushed to that branch.

Vercel's temporary filesystem is not durable. The SQLite database and uploaded PDFs can disappear when an instance restarts, and separate instances may not share them. The public teacher page also has no login. Use the Vercel deployment only for a temporary demo; the local Wi-Fi version is the supported way to keep lessons and restrict teacher access.

## Contributing

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for the development and pull request workflow.

## License

MIT; see [LICENSE](LICENSE).
