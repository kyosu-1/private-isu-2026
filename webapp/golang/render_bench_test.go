package main

import (
	"io"
	"testing"
	"time"
)

// テンプレート版と手書き版のどちらが実際に速いのかを直接比べる。
// pprof が「テンプレートが38%」と言っていても、置き換えて速くなるとは限らない。
func benchPosts() []Post {
	now := time.Now()
	posts := make([]Post, 20)
	for i := range posts {
		p := &posts[i]
		p.ID = 10000 + i
		p.UserID = i + 1
		p.Body = "テスト投稿の本文です。記号も入れる: <b>&\"'+</b> ～(=^･ω･^)ﾉ☆"
		p.Mime = "image/jpeg"
		p.CreatedAt = now
		p.CreatedAtISO = now.Format(ISO8601Format)
		p.ImageURL = "/image/" + string(rune('0'+i%10)) + ".jpg"
		p.CommentCount = 13
		p.CSRFToken = "0123456789abcdef0123456789abcdef"
		p.User = User{ID: i + 1, AccountName: "user" + string(rune('a'+i%26))}
		p.Comments = make([]Comment, 3)
		for j := range p.Comments {
			p.Comments[j] = Comment{
				ID: j, PostID: p.ID, UserID: j + 1,
				Comment: "コメント本文 <script>alert(1)</script> & もっと長い日本語のテキスト",
				User:    User{ID: j + 1, AccountName: "commenter" + string(rune('a'+j))},
			}
		}
	}
	return posts
}

func BenchmarkTemplate(b *testing.B) {
	initTemplates()
	posts := benchPosts()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := tmplPosts.Execute(io.Discard, posts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkHandwritten(b *testing.B) {
	posts := benchPosts()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf := renderPostsBytes(posts)
		io.Discard.Write(buf)
		releasePostsBuf(buf)
	}
}
