package domain_test

import (
	"errors"
	"testing"
	"time"

	"backend-assesment/internal/domain"
)

func TestCursorEncodeDecode(t *testing.T) {
	ts := time.Date(2026, 12, 1, 6, 42, 15, 123456000, time.UTC)
	id := "art-0000123"

	encoded := domain.EncodeCursor(ts, id)
	if encoded == "" {
		t.Fatal("expected non-empty encoded cursor")
	}

	decoded, err := domain.DecodeCursor(encoded)
	if err != nil {
		t.Fatalf("unexpected decode error: %v", err)
	}

	if !decoded.CreatedAt.Equal(ts) {
		t.Errorf("created_at mismatch: got %v, want %v", decoded.CreatedAt, ts)
	}
	if decoded.ID != id {
		t.Errorf("id mismatch: got %q, want %q", decoded.ID, id)
	}
}

func TestDecodeCursor_InvalidCases(t *testing.T) {
	tests := []struct {
		name    string
		encoded string
		wantErr bool
	}{
		{
			name:    "empty cursor returns zero value without error",
			encoded: "",
			wantErr: false,
		},
		{
			name:    "invalid base64",
			encoded: "%%%not-base64%%%",
			wantErr: true,
		},
		{
			name:    "missing delimiter pipe",
			encoded: "MjAyNi0xMi0wMVQwNjo0MjowMFo",
			wantErr: true,
		},
		{
			name:    "invalid timestamp format",
			encoded: "YmFkLXRpbWVzdGFtcHxhcnQtMQ", // "bad-timestamp|art-1"
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := domain.DecodeCursor(tc.encoded)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for case %q, got nil", tc.name)
				}
				if !errors.Is(err, domain.ErrInvalidInput) {
					t.Errorf("expected ErrInvalidInput, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}