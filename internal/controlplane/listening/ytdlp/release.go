package ytdlp

// The two programs YouTube's and TikTok's yt-dlp reads need (issue #1374), each pinned to one release with the size and
// SHA-256 of each system's file, as the control plane pins its ffmpeg (internal/controlplane/videos/ffmpeg/release.go)
// and the shared browser its programs (internal/controlplane/browser/release.go).
//
// yt-dlp is its official standalone Linux build, yt-dlp_linux and yt-dlp_linux_aarch64 (yt-dlp README.md
// "RELEASE FILES"): PyInstaller-bundled, with the yt-dlp-ejs scripts YouTube's JavaScript challenges are solved with
// already inside (yt-dlp wiki "EJS", step 2: "Official PyInstaller-bundled executable ... No additional action
// required"). It is under the Unlicense, the bundle under the GPLv3+ (README.md "LICENSE"); the control plane fetches it
// from its publisher itself. Those scripts need a JavaScript runtime, and Deno is the one yt-dlp recommends and enables
// by default (README.md "DEPENDENCIES", wiki "EJS" step 1, minimum 2.3.0): its `deno` build, not `denort` (the same
// page), MIT-licensed.
//
// The sizes and checksums are the ones GitHub publishes for the files (the assets' digest), read on 2026-11-29; the
// linux/amd64 files were fetched and matched that day, and yt-dlp's also against its release's SHA2-256SUMS. To move the
// pin: take the newest release of each (`gh api repos/yt-dlp/yt-dlp/releases/latest` and
// `gh api repos/denoland/deno/releases/latest`), and write the version and each file's size and digest here
// (`--jq '.assets[] | "\(.name) \(.size) \(.digest)"'`). yt-dlp follows YouTube's changes in its releases, so its pin
// is moved when YouTube's reads start failing (last30days prescriptions.py "yt-dlp is installed but stale"). When it
// moves, check that the new release's TikTok extractor still raises the five messages of its JavaScript challenge
// (_solve_challenge_and_set_cookies, extractor/tiktok.py:223-259 in 2026.11.23) that the listening package treats as a
// refusal (tiktokChallengeFailed, listening/youtube.go; issue #1583): if their wording changed, that failure is
// broken again.

// release is one system's file of a program.
type release struct {
	URL    string
	SHA256 string
	// Bytes is the file's size, checked before its checksum.
	Bytes int64
	// Member is the program's file inside the .zip the release is; empty when the file is the program itself.
	Member string
}

// program is a pinned program with a file for each system, by "os/arch".
type program struct {
	Name     string
	Version  string
	Releases map[string]release
}

func ytDlp() program {
	const (
		version = "2026.11.23"
		base    = "https://github.com/yt-dlp/yt-dlp/releases/download/" + version + "/"
	)

	return program{
		Name: "yt-dlp", Version: version,
		Releases: map[string]release{
			"linux/amd64": {
				URL:    base + "yt-dlp_linux",
				SHA256: "249ddb058234276bc449b9cd9492aad9f133bda5923c61a9e39983ae114ef17d",
				Bytes:  41_184_064,
			},
			"linux/arm64": {
				URL:    base + "yt-dlp_linux_aarch64",
				SHA256: "fb847a2e4a9ddc8cf5fcfb4bb7f42ba8969ecf72068def0278074f9d300bd13c",
				Bytes:  40_807_480,
			},
		},
	}
}

func deno() program {
	const (
		version = "2.9.8"
		base    = "https://github.com/denoland/deno/releases/download/v" + version + "/"
	)

	return program{
		Name: "deno", Version: version,
		Releases: map[string]release{
			"linux/amd64": {
				URL:    base + "deno-x86_64-unknown-linux-gnu.zip",
				SHA256: "e890975bc2549807bbcc0b584ffafda72cc7c93349dd99c80483dd784f6c4609",
				Bytes:  41_963_064,
				Member: "deno",
			},
			"linux/arm64": {
				URL:    base + "deno-aarch64-unknown-linux-gnu.zip",
				SHA256: "d49596c20b9788cf8f5d8ddf644103d4bde56ed239753f0bdb92ba9361d51905",
				Bytes:  40_120_596,
				Member: "deno",
			},
		},
	}
}
