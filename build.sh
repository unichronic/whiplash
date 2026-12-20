#!/bin/sh
# Builds the Go core into the Android app (android/app/libs/wpass.aar).
# Needs: Go, Android SDK + NDK (ANDROID_HOME, ANDROID_NDK_HOME). Then: cd android && gradle assembleRelease
set -eu
cd "$(dirname "$0")"
go test ./...
export PATH="$(go env GOPATH)/bin:$PATH"
go install golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind # versions pinned in go.mod
gomobile bind -target=android/arm64 -androidapi 26 -trimpath -ldflags="-s -w${WPASS_TEST_KEY:+ -X github.com/unichronic/whiplash/mobile.testKey=$WPASS_TEST_KEY}" \
  -o android/app/libs/wpass.aar ./mobile
ls -lh android/app/libs/wpass.aar
