// posts.imgdata に入っている画像を public/image/ 配下にファイルとして書き出す。
//
// nginx に直接配信させるための一括書き出し。既にあるファイルは飛ばすので、
// 何度実行してもよい。環境を作り直したあとに一度だけ流す想定
// (tools/deploy/dump-images.sh / make dump-images)。
//
// 画像の中身は一切変換しない。DBのバイト列をそのまま書くだけなので、
// 「画像および動画等のメディアファイルの内容を変更しない」というレギュレーションを満たす。
package main

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"

	_ "github.com/go-sql-driver/mysql"
)

func extFor(mime string) string {
	switch mime {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	}
	return ""
}

func main() {
	dir := os.Getenv("IMAGE_DIR")
	if dir == "" {
		dir = "../public/image"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}

	user := envOr("ISUCONP_DB_USER", "isuconp")
	pass := os.Getenv("ISUCONP_DB_PASSWORD")
	host := envOr("ISUCONP_DB_HOST", "localhost")
	port := envOr("ISUCONP_DB_PORT", "3306")
	name := envOr("ISUCONP_DB_NAME", "isuconp")

	dsn := fmt.Sprintf("%s:%s@tcp(%s:%s)/%s", user, pass, host, port, name)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	// 1万件分のBLOBを一度に持つとメモリが足りないので、idだけ先に引いて1件ずつ読む。
	rows, err := db.Query("SELECT `id`, `mime` FROM `posts` ORDER BY `id`")
	if err != nil {
		log.Fatal(err)
	}
	type item struct {
		id   int
		mime string
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.mime); err != nil {
			log.Fatal(err)
		}
		items = append(items, it)
	}
	rows.Close()

	written, skipped := 0, 0
	for _, it := range items {
		ext := extFor(it.mime)
		if ext == "" {
			continue
		}
		p := filepath.Join(dir, fmt.Sprintf("%d%s", it.id, ext))
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			skipped++
			continue
		}

		var data []byte
		if err := db.QueryRow("SELECT `imgdata` FROM `posts` WHERE `id` = ?", it.id).Scan(&data); err != nil {
			log.Printf("id=%d: %v", it.id, err)
			continue
		}
		// 書きかけのファイルが配信されないよう、別名で書いてから rename する
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			log.Fatal(err)
		}
		if err := os.Rename(tmp, p); err != nil {
			log.Fatal(err)
		}
		written++
		if written%1000 == 0 {
			log.Printf("written %d ...", written)
		}
	}

	log.Printf("done: written=%d skipped=%d dir=%s", written, skipped, dir)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
