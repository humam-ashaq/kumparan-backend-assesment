package domain

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrNotFound       = errors.New("resource not found")
	ErrAuthorNotFound = errors.New("author not found")
	ErrInvalidInput   = errors.New("invalid input")
)

type Author struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Article struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	Author    Author    `json:"author"`
}

type CreateArticleRequest struct {
	ID         string `json:"id,omitempty"`
	AuthorID   string `json:"author_id"`
	AuthorName string `json:"author_name,omitempty"`
	Title      string `json:"title"`
	Body       string `json:"body"`
}

type UpdateArticleRequest struct {
	Title *string `json:"title,omitempty"`
	Body  *string `json:"body,omitempty"`
}

type ListArticlesParams struct {
	Query  string
	Author string
	Cursor string
	Limit  int
}

type ArticleListResponse struct {
	Data       []Article `json:"data"`
	NextCursor string    `json:"next_cursor,omitempty"`
	HasMore    bool      `json:"has_more"`
}

type Cursor struct {
	CreatedAt time.Time
	ID        string
}

func EncodeCursor(createdAt time.Time, id string) string {
	raw := fmt.Sprintf("%s|%s", createdAt.UTC().Format(time.RFC3339Nano), id)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func DecodeCursor(encoded string) (Cursor, error) {
	if encoded == "" {
		return Cursor{}, nil
	}

	b, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Cursor{}, fmt.Errorf("%w: invalid cursor encoding", ErrInvalidInput)
	}

	parts := strings.SplitN(string(b), "|", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return Cursor{}, fmt.Errorf("%w: malformed cursor payload", ErrInvalidInput)
	}

	ts, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return Cursor{}, fmt.Errorf("%w: invalid cursor timestamp", ErrInvalidInput)
	}

	return Cursor{
		CreatedAt: ts.UTC(),
		ID:        parts[1],
	}, nil
}