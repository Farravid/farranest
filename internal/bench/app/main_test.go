package main

import "testing"

// Deleting a couple of thumbnails must not leave room for the app to work.
func TestUploadNeedsMoreThanAThumbnail(t *testing.T) {
	if len(upload) < 4*thumbnail {
		t.Errorf("an upload is %d bytes and a thumbnail %d", len(upload), thumbnail)
	}
}
