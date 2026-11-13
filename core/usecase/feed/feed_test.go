package feed

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"blogroam/core/model"
	"blogroam/core/port"
)

type fakeReader struct {
	gotQuery port.FeedQuery
	articles []*model.Article
	err      error
}

func (r *fakeReader) Feed(_ context.Context, q port.FeedQuery) ([]*model.Article, error) {
	r.gotQuery = q
	return r.articles, r.err
}

func (r *fakeReader) Search(context.Context, port.SearchQuery) ([]*model.Article, error) {
	return nil, errors.New("not used in this test")
}

func TestListPassesQueryAndReturnsArticles(t *testing.T) {
	want := []*model.Article{{ID: "a1", Title: "t1"}, {ID: "a2", Title: "t2"}}
	fr := &fakeReader{articles: want}
	uc := New(fr)

	q := port.FeedQuery{Cursor: "cur", Limit: 30, Tag: "Go"}
	got, err := uc.List(context.Background(), q)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List returned %+v, want %+v", got, want)
	}
	if fr.gotQuery != q {
		t.Fatalf("query not passed through: %+v", fr.gotQuery)
	}
}

func TestListPropagatesReaderError(t *testing.T) {
	fr := &fakeReader{err: errors.New("db down")}
	uc := New(fr)
	if _, err := uc.List(context.Background(), port.FeedQuery{}); err == nil {
		t.Fatal("want error propagation from reader")
	}
}
