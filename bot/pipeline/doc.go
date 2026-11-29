// Package pipeline is the front-end-agnostic music acquisition pipeline:
// resolve a query to a platform track, fetch track metadata and download info
// (deduplicated), then download, normalise, cover, tag and verify the audio.
//
// It must not depend on Telegram (telego) or any other delivery front end, so
// the Telegram handler, the HTTP API and the library service can all share it.
package pipeline
