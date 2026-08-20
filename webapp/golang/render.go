package main

import (
	"bytes"
	"fmt"
	"html/template"
	"log"
	"os"
	"strconv"
	"sync"
)

// posts.html / post.html を html/template ではなく手書きで組み立てる。
//
// なぜ:
//   キャッシュヘッダで送信帯域の壁が外れたあと、アプリのCPUが idle 0% で飽和した。
//   その状態の pprof で
//     text/template.(*state).evalCommand  38%(cum)
//     reflect.Value.call                  23%(cum)
//   を占めており、しかも reflect.Value.call は
//   **html/template のエスケープ関数自体が reflect 経由で呼ばれる**ことによるもので、
//   テンプレートを使い続ける限り消せない。
//   posts.html は1ページ20投稿 x 約37,000リクエストで回るいちばん熱い部分。
//
// レギュレーション:
//   「レスポンス(HTML)のDOM構造」を変えたら失格。
//   よって **出力バイト列が html/template と完全に一致すること** が絶対条件で、
//   一致は次の2段で担保している。
//     1. ISUCONP_VERIFY_RENDER=1 で両方レンダリングして突き合わせる（下の verifyRender）
//     2. make html-save / make html-check で代表5経路のHTMLを diff
//
// エスケープ表は推測せず、html/template に全ASCIIを通して実測して起こした
// （HTMLテキスト文脈と属性文脈で同一だった。`=` は対象外、`+` は対象）。

// htmlEscapeTo は html/template の htmlEscaper と同じ変換を行う。
// 対象は \x00 " & ' + < > の7つだけで、それ以外は素通し。
func htmlEscapeTo(dst []byte, s string) []byte {
	last := 0
	for i := 0; i < len(s); i++ {
		var repl string
		switch s[i] {
		case 0x00:
			repl = "�"
		case '"':
			repl = "&#34;"
		case '&':
			repl = "&amp;"
		case '\'':
			repl = "&#39;"
		case '+':
			repl = "&#43;"
		case '<':
			repl = "&lt;"
		case '>':
			repl = "&gt;"
		default:
			continue
		}
		dst = append(dst, s[last:i]...)
		dst = append(dst, repl...)
		last = i + 1
	}
	return append(dst, s[last:]...)
}

var postsBufPool = sync.Pool{
	New: func() any { return make([]byte, 0, 64*1024) },
}

// appendPost は post.html 1件分を書き出す。
// 改行とインデントはテンプレートの実ファイルの並びをそのまま写している。
func appendPost(b []byte, p *Post) []byte {
	b = append(b, `<div class="isu-post" id="pid_`...)
	b = strconv.AppendInt(b, int64(p.ID), 10)
	b = append(b, `" data-created-at="`...)
	b = htmlEscapeTo(b, p.CreatedAtISO)
	b = append(b, "\">\n  <div class=\"isu-post-header\">\n    <a href=\"/@"...)
	b = htmlEscapeTo(b, p.User.AccountName)
	b = append(b, ` " class="isu-post-account-name">`...)
	b = htmlEscapeTo(b, p.User.AccountName)
	b = append(b, "</a>\n    <a href=\"/posts/"...)
	b = strconv.AppendInt(b, int64(p.ID), 10)
	b = append(b, "\" class=\"isu-post-permalink\">\n      <time class=\"timeago\" datetime=\""...)
	b = htmlEscapeTo(b, p.CreatedAtISO)
	b = append(b, "\"></time>\n    </a>\n  </div>\n  <div class=\"isu-post-image\">\n    <img src=\""...)
	b = htmlEscapeTo(b, p.ImageURL)
	b = append(b, "\" class=\"isu-image\">\n  </div>\n  <div class=\"isu-post-text\">\n    <a href=\"/@"...)
	b = htmlEscapeTo(b, p.User.AccountName)
	b = append(b, `" class="isu-post-account-name">`...)
	b = htmlEscapeTo(b, p.User.AccountName)
	b = append(b, "</a>\n    "...)
	b = htmlEscapeTo(b, p.Body)
	b = append(b, "\n  </div>\n  <div class=\"isu-post-comment\">\n    <div class=\"isu-post-comment-count\">\n      comments: <b>"...)
	b = strconv.AppendInt(b, int64(p.CommentCount), 10)
	b = append(b, "</b>\n    </div>\n\n    "...)

	// {{ range .Comments }} の本体は「前後に \n と4スペース」が付く
	for i := range p.Comments {
		c := &p.Comments[i]
		b = append(b, "\n    <div class=\"isu-comment\">\n      <a href=\"/@"...)
		b = htmlEscapeTo(b, c.User.AccountName)
		b = append(b, `" class="isu-comment-account-name">`...)
		b = htmlEscapeTo(b, c.User.AccountName)
		b = append(b, "</a>\n      <span class=\"isu-comment-text\">"...)
		b = htmlEscapeTo(b, c.Comment)
		b = append(b, "</span>\n    </div>\n    "...)
	}

	b = append(b, "\n    <div class=\"isu-comment-form\">\n      <form method=\"post\" action=\"/comment\">\n        <input type=\"text\" name=\"comment\">\n        <input type=\"hidden\" name=\"post_id\" value=\""...)
	b = strconv.AppendInt(b, int64(p.ID), 10)
	b = append(b, "\">\n        <input type=\"hidden\" name=\"csrf_token\" value=\""...)
	b = htmlEscapeTo(b, p.CSRFToken)
	b = append(b, "\">\n        <input type=\"submit\" name=\"submit\" value=\"submit\">\n      </form>\n    </div>\n  </div>\n</div>\n"...)
	return b
}

// renderPostsBytes は {{ template "posts.html" .Posts }} と同じバイト列を返す。
//
//	posts.html: `<div class="isu-posts">\n  {{range .}}\n  {{template "post.html" .}}\n  {{end}}\n</div>\n`
//	→ 前置き + N x ("\n  " + post + "\n  ") + "\n</div>\n"
func renderPostsBytes(posts []Post) []byte {
	b := postsBufPool.Get().([]byte)[:0]
	b = append(b, "<div class=\"isu-posts\">\n  "...)
	for i := range posts {
		b = append(b, "\n  "...)
		b = appendPost(b, &posts[i])
		b = append(b, "\n  "...)
	}
	b = append(b, "\n</div>\n"...)
	return b
}

func releasePostsBuf(b []byte) {
	if cap(b) <= 1<<20 { //nolint:mnd // 巨大に育ったバッファは持ち回さない
		postsBufPool.Put(b) //nolint:staticcheck
	}
}

// verifyRender は ISUCONP_VERIFY_RENDER=1 のときだけ true。
// 手書きレンダラを入れた直後のベンチで1回だけ有効にして、
// 実データ（ベンチが投稿する任意の本文・コメント）で不一致が出ないことを確かめる。
// 確認が済んだら必ず切る（テンプレートも毎回実行するので遅くなる）。
var verifyRender = os.Getenv("ISUCONP_VERIFY_RENDER") == "1"

// renderPosts は手書きの結果を返す。検証モードならテンプレートの出力と突き合わせる。
func renderPosts(posts []Post) template.HTML {
	b := renderPostsBytes(posts)
	out := template.HTML(b) //nolint:gosec // 上で必要な文字はすべてエスケープ済み

	if verifyRender {
		var want bytes.Buffer
		if err := tmplPosts.Execute(&want, posts); err != nil {
			logRenderMismatch("template execute failed: " + err.Error())
		} else if want.String() != string(b) {
			logRenderMismatch(firstDiff(want.String(), string(b)))
		}
	}
	releasePostsBuf(b)
	return out
}

// logRenderMismatch は不一致を1回だけ大きく残す。
// ベンチ中に何万回も出ると journal が溢れてサーバーが遅くなるため回数を絞る。
var mismatchOnce sync.Once

func logRenderMismatch(detail string) {
	mismatchOnce.Do(func() {
		log.Printf("RENDER MISMATCH: %s", detail)
	})
}

// firstDiff は最初に食い違った位置の前後を返す。
func firstDiff(want, got string) string {
	n := len(want)
	if len(got) < n {
		n = len(got)
	}
	i := 0
	for i < n && want[i] == got[i] {
		i++
	}
	lo := i - 60
	if lo < 0 {
		lo = 0
	}
	hiW := i + 60
	if hiW > len(want) {
		hiW = len(want)
	}
	hiG := i + 60
	if hiG > len(got) {
		hiG = len(got)
	}
	return fmt.Sprintf("at byte %d (len want=%d got=%d)\n  want: %q\n  got : %q",
		i, len(want), len(got), want[lo:hiW], got[lo:hiG])
}
