package main

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	_ "net/http/pprof"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bradfitz/gomemcache/memcache"
	gsm "github.com/bradleypeabody/gorilla-sessions-memcache"
	"github.com/go-chi/chi/v5"
	mysql "github.com/go-sql-driver/mysql"
	"github.com/gorilla/sessions"
	"github.com/jmoiron/sqlx"
)

var (
	db    *sqlx.DB
	store *gsm.MemcacheStore
)

const (
	postsPerPage  = 20
	ISO8601Format = "2006-01-02T15:04:05-07:00"
	UploadLimit   = 10 * 1024 * 1024 // 10mb
)

type User struct {
	ID          int       `db:"id"`
	AccountName string    `db:"account_name"`
	Passhash    string    `db:"passhash"`
	Authority   int       `db:"authority"`
	DelFlg      int       `db:"del_flg"`
	CreatedAt   time.Time `db:"created_at"`
}

type Post struct {
	ID           int       `db:"id"`
	UserID       int       `db:"user_id"`
	Imgdata      []byte    `db:"imgdata"`
	Body         string    `db:"body"`
	Mime         string    `db:"mime"`
	CreatedAt    time.Time `db:"created_at"`
	CommentCount int
	Comments     []Comment
	User         User
	CSRFToken    string

	// テンプレートから reflect 経由でメソッド呼び出し/FuncMap呼び出しをさせないための
	// 事前計算。pprof で text/template の evalCommand が累積38%、
	// reflect.Value.call が24%を占めており、その大半が
	//   {{.CreatedAt.Format "..."}} (1投稿につき2回のメソッド呼び出し)
	//   {{imageURL .}}              (1投稿につき1回のFuncMap呼び出し)
	// だった。1ページ20投稿 x 25,000リクエストで数百万回になる。
	// **出力されるHTMLは1バイトも変わらない**（テンプレート側の参照を差し替えるだけ）。
	ImageURL     string
	CreatedAtISO string
}

type Comment struct {
	ID        int       `db:"id"`
	PostID    int       `db:"post_id"`
	UserID    int       `db:"user_id"`
	Comment   string    `db:"comment"`
	CreatedAt time.Time `db:"created_at"`
	User      User
}

var memcacheClient *memcache.Client

func init() {
	memdAddr := os.Getenv("ISUCONP_MEMCACHED_ADDRESS")
	if memdAddr == "" {
		memdAddr = "localhost:11211"
	}
	memcacheClient = memcache.New(memdAddr)
	store = gsm.NewMemcacheStore(memcacheClient, "iscogram_", []byte("sendagaya"))
	log.SetFlags(log.Ldate | log.Ltime | log.Lshortfile)
}

func dbInitialize(ctx context.Context) {
	sqls := []string{
		"DELETE FROM users WHERE id > 1000",
		"DELETE FROM posts WHERE id > 10000",
		"DELETE FROM comments WHERE id > 100000",
		"UPDATE users SET del_flg = 0",
		"UPDATE users SET del_flg = 1 WHERE id % 50 = 0",
	}

	for _, sql := range sqls {
		db.ExecContext(ctx, sql)
	}

	// del_flg がまとめて書き換わるので、キャッシュは差分更新ではなく作り直す。
	if err := reloadUserCache(ctx); err != nil {
		log.Print(err)
	}

	// セッションストア(memcached)も初期化する。
	//
	// DBだけ初期化してmemcachedを放置すると、前回までのセッションが積み上がって
	// 上限(64MB)に張り付き、eviction でログイン中のセッションが消える。
	// 実測: 1ベンチだけで cmd_set 446,138 / bytes 63.5MB / evictions 72,396。
	// 消えたセッションはシナリオを途中で壊し、「リクエストに失敗しました」が
	// 数千件出てスコアが半減した (869,580 -> 483,262、fail 0 -> 7,383)。
	//
	// 初期化後のセッションはどれも意味を持たないので、捨てて問題ない。
	if err := memcacheClient.FlushAll(); err != nil {
		log.Print(err)
	}
}

func tryLogin(ctx context.Context, accountName, password string) *User {
	// POST /login は1ベンチで15,000回以上呼ばれる。account_name での引き当てを
	// キャッシュから行い、DBまで行かないようにする。
	// del_flg の判定はキャッシュ側の値で行う（BAN は書き込み時に同期反映している）。
	if cu, ok := cachedUserByAccount(accountName); ok {
		if cu.DelFlg != 0 {
			return nil
		}
		if calculatePasshash(ctx, cu.AccountName, password) == cu.Passhash {
			u := cu
			return &u
		}
		return nil
	}

	u := User{}
	err := db.GetContext(ctx, &u, "SELECT * FROM users WHERE account_name = ? AND del_flg = 0", accountName)
	if err != nil {
		return nil
	}
	putUserCache(u)

	if calculatePasshash(ctx, u.AccountName, password) == u.Passhash {
		return &u
	} else {
		return nil
	}
}

func validateUser(accountName, password string) bool {
	return regexp.MustCompile(`\A[0-9a-zA-Z_]{3,}\z`).MatchString(accountName) &&
		regexp.MustCompile(`\A[0-9a-zA-Z_]{6,}\z`).MatchString(password)
}

// 元の実装は 1回のdigestごとに bash + openssl + sed の3プロセスを fork/exec していた。
// ログイン1回で calculatePasshash -> calculateSalt と2回digestするので6プロセス。
// `openssl dgst -sha512` の出力は入力バイト列のSHA-512を小文字16進で並べたものなので、
// Goの crypto/sha512 で完全に同じ文字列が得られる（パスワードハッシュの互換性は保たれる）。
func digest(ctx context.Context, src string) string {
	sum := sha512.Sum512([]byte(src))
	return hex.EncodeToString(sum[:])
}

func calculateSalt(ctx context.Context, accountName string) string {
	return digest(ctx, accountName)
}

func calculatePasshash(ctx context.Context, accountName, password string) string {
	return digest(ctx, password+":"+calculateSalt(ctx, accountName))
}

// users は1000行程度しかなく、変更されるのは
//
//	登録(postRegister) / BAN(postAdminBanned) / 初期化(dbInitialize)
//
// の3か所だけ。それなのに1ベンチで 63,208 回引かれており、
// しかも getSessionUser 経由で **全リクエストのレイテンシ経路**に乗っていた。
//
// アプリは1プロセスなので、書き込み側で同期的に更新すれば
// 「POSTしたデータが直後のGETに反映されること」を満たしたままキャッシュできる。
// 非同期にしたり TTL で expire させたりは**しない**（それをやると採点条件を落とす）。
var userCache = struct {
	sync.RWMutex
	byID      map[int]User
	byAccount map[string]User
}{byID: map[int]User{}, byAccount: map[string]User{}}

// reloadUserCache はDBから全ユーザーを読み直す。起動時と初期化時に使う。
func reloadUserCache(ctx context.Context) error {
	var us []User
	if err := db.SelectContext(ctx, &us, "SELECT * FROM `users`"); err != nil {
		return err
	}
	m := make(map[int]User, len(us))
	byAcc := make(map[string]User, len(us))
	for _, u := range us {
		m[u.ID] = u
		byAcc[u.AccountName] = u
	}
	userCache.Lock()
	userCache.byID = m
	userCache.byAccount = byAcc
	userCache.Unlock()
	return nil
}

// putUserCache は1件だけ差し替える。登録とBANで使う。
func putUserCache(u User) {
	userCache.Lock()
	userCache.byID[u.ID] = u
	userCache.byAccount[u.AccountName] = u
	userCache.Unlock()
}

func banUserCache(id int) {
	userCache.Lock()
	if u, ok := userCache.byID[id]; ok {
		u.DelFlg = 1
		userCache.byID[id] = u
		userCache.byAccount[u.AccountName] = u
	}
	userCache.Unlock()
}

// cachedUserByID は見つからなければ ok=false を返す。
// 呼び出し側でDBにフォールバックできるようにしてある（取りこぼしで404を出さないため）。
func cachedUserByID(id int) (User, bool) {
	userCache.RLock()
	u, ok := userCache.byID[id]
	userCache.RUnlock()
	return u, ok
}

func cachedUserByAccount(name string) (User, bool) {
	userCache.RLock()
	u, ok := userCache.byAccount[name]
	userCache.RUnlock()
	return u, ok
}

func getSession(r *http.Request) *sessions.Session {
	session, _ := store.Get(r, "isuconp-go.session")

	return session
}

func getSessionUser(r *http.Request) User {
	ctx := r.Context()
	session := getSession(r)
	uid, ok := session.Values["user_id"]
	if !ok || uid == nil {
		return User{}
	}

	id, ok := toInt(uid)
	if !ok {
		return User{}
	}
	if u, ok := cachedUserByID(id); ok {
		return u
	}

	u := User{}
	err := db.GetContext(ctx, &u, "SELECT * FROM `users` WHERE `id` = ?", id)
	if err != nil {
		return User{}
	}
	putUserCache(u)

	return u
}

// toInt はセッションに入っている user_id を int にする。
// gorilla/sessions は gob で復元するので、入れたときの型(int64)のまま返ってくる。
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

func getFlash(w http.ResponseWriter, r *http.Request, key string) string {
	session := getSession(r)
	value, ok := session.Values[key]

	if !ok || value == nil {
		return ""
	} else {
		delete(session.Values, key)
		session.Save(r, w)
		return value.(string)
	}
}

// makePosts は元々、投稿1件ごとに
//
//	コメント数(1) + コメント本体(1) + コメント投稿者(N) + 投稿者(1)
//
// を個別に引いていた。20件表示で約120クエリ/リクエストになる典型的なN+1。
// 投稿IDをまとめてIN句で一度に引き、Go側で組み立てる。
// 取得結果・並び順は元の実装と同じになるようにしてある。
func makePosts(ctx context.Context, results []Post, csrfToken string, allComments bool) ([]Post, error) {
	if len(results) == 0 {
		return nil, nil
	}

	postIDs := make([]int, 0, len(results))
	for _, p := range results {
		postIDs = append(postIDs, p.ID)
	}

	// --- コメント数 ---
	countByPost := make(map[int]int, len(postIDs))
	{
		q, args, err := sqlx.In(
			"SELECT `post_id`, COUNT(*) AS `count` FROM `comments`"+
				" WHERE `post_id` IN (?) GROUP BY `post_id`", postIDs)
		if err != nil {
			return nil, err
		}
		rows := []struct {
			PostID int `db:"post_id"`
			Count  int `db:"count"`
		}{}
		if err := db.SelectContext(ctx, &rows, q, args...); err != nil {
			return nil, err
		}
		for _, r := range rows {
			countByPost[r.PostID] = r.Count
		}
	}

	// --- コメント本体 ---
	// 元は投稿ごとに ORDER BY created_at DESC [LIMIT 3]。
	// まとめて新しい順に取り、Go側で投稿ごとに先頭3件だけ残す。
	commentsByPost := make(map[int][]Comment, len(postIDs))
	{
		q, args, err := sqlx.In(
			"SELECT * FROM `comments` WHERE `post_id` IN (?)"+
				" ORDER BY `post_id` ASC, `created_at` DESC, `id` DESC", postIDs)
		if err != nil {
			return nil, err
		}
		var all []Comment
		if err := db.SelectContext(ctx, &all, q, args...); err != nil {
			return nil, err
		}
		for _, c := range all {
			if !allComments && len(commentsByPost[c.PostID]) >= 3 {
				continue
			}
			commentsByPost[c.PostID] = append(commentsByPost[c.PostID], c)
		}
	}

	// --- 投稿者とコメント投稿者をまとめて引く ---
	userIDSet := make(map[int]struct{})
	for _, p := range results {
		userIDSet[p.UserID] = struct{}{}
	}
	for _, cs := range commentsByPost {
		for _, c := range cs {
			userIDSet[c.UserID] = struct{}{}
		}
	}
	userByID := make(map[int]User, len(userIDSet))
	var missing []int
	for id := range userIDSet {
		if u, ok := cachedUserByID(id); ok {
			userByID[id] = u
			continue
		}
		missing = append(missing, id)
	}
	// キャッシュに無いものだけDBから引く（通常は0件）
	if len(missing) > 0 {
		q, args, err := sqlx.In("SELECT * FROM `users` WHERE `id` IN (?)", missing)
		if err != nil {
			return nil, err
		}
		var us []User
		if err := db.SelectContext(ctx, &us, q, args...); err != nil {
			return nil, err
		}
		for _, u := range us {
			userByID[u.ID] = u
			putUserCache(u)
		}
	}

	var posts []Post
	for _, p := range results {
		p.CommentCount = countByPost[p.ID]

		comments := commentsByPost[p.ID]
		for i := range comments {
			comments[i].User = userByID[comments[i].UserID]
		}
		// reverse（元の実装と同じく、取得した新しい順を古い順に並べ直す）
		for i, j := 0, len(comments)-1; i < j; i, j = i+1, j-1 {
			comments[i], comments[j] = comments[j], comments[i]
		}
		p.Comments = comments

		p.User = userByID[p.UserID]
		p.CSRFToken = csrfToken
		p.ImageURL = imageURL(p)
		p.CreatedAtISO = p.CreatedAt.Format(ISO8601Format)

		if p.User.DelFlg == 0 {
			posts = append(posts, p)
		}
		if len(posts) >= postsPerPage {
			break
		}
	}

	return posts, nil
}

func imageURL(p Post) string {
	ext := ""
	if p.Mime == "image/jpeg" {
		ext = ".jpg"
	} else if p.Mime == "image/png" {
		ext = ".png"
	} else if p.Mime == "image/gif" {
		ext = ".gif"
	}

	return "/image/" + strconv.Itoa(p.ID) + ext
}

// 画像は public/image/<id>.<ext> にファイルとしても持ち、nginxに直接配信させる。
// DBのバイト列をそのまま書くだけで中身は変換しない。
const imageDir = "../public/image"

func imagePath(id int, mime string) string {
	ext := ""
	switch mime {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/gif":
		ext = ".gif"
	default:
		return ""
	}
	return filepath.Join(imageDir, strconv.Itoa(id)+ext)
}

// saveImageFile は書きかけのファイルがnginxに配信されないよう、
// 一時ファイルに書いてから rename する（同一ディレクトリなのでrenameは原子的）。
//
// 一時ファイル名は **呼び出しごとにユニークでなければならない**。
// 以前は "<path>.tmp<pid>" にしていたため、同じ画像IDに対する保存が並行すると
// 両者が同じ一時ファイルを掴み、先に rename した方が勝って後続が ENOENT になった。
// postIndex ではそれがレスポンス未書き込み(=302を返さない)に化けて
// 「リダイレクト先URLが正しくありません」というベンチ失敗になっていた。
// os.CreateTemp なら名前の一意性はOSが保証する。
func saveImageFile(id int, mime string, data []byte) error {
	p := imagePath(id, mime)
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(imageDir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(imageDir, ".tmp-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // rename に成功していれば既に無いので害はない

	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil { // CreateTemp は 0600 で作る
		return err
	}
	// rename は既存ファイルがあっても上書きで成功する（Linux）。
	// 同じ画像を並行して保存しても、どちらも同じ中身なので勝敗はどうでもよい。
	return os.Rename(tmp, p)
}

// cleanupImageFiles は初期化時に、初期データの範囲外(id > 10000)の画像ファイルを消す。
//
// GET /initialize は posts の id > 10000 を消すが、対応する画像ファイルは残る。
// ベンチ1回あたり1000件以上投稿されるので、放っておくとディスクが埋まって
// 競技が続けられなくなる（実際に 15GB のうち 85% まで到達した）。
// 消す対象は「消えた投稿の画像」だけなので、採点に影響しない。
//
// 削除対象の一覧は **同期的に** 確定させ、実際の unlink だけを非同期にする。
//   - 同期にした理由: 一覧を取ったあとに投稿された画像は対象に入らない。
//     非同期側で「今 id > 10000 のファイル」を数え直すと、ベンチ開始直後に
//     投稿された画像を消してしまい、POST直後のGETが404になって失敗する。
//   - 非同期にした理由: 1300件の unlink に実測4秒かかっており、
//     GET /initialize が10秒を超えると **スコアが無効になる**。
//     消えた投稿の画像なので、レスポンスを返したあとに消しても誰も困らない。
func cleanupImageFiles() {
	entries, err := os.ReadDir(imageDir)
	if err != nil {
		return
	}

	var doomed []string
	for _, e := range entries {
		name := e.Name()
		// 書きかけの一時ファイルも掃除する
		if strings.HasPrefix(name, ".tmp-") {
			doomed = append(doomed, filepath.Join(imageDir, name))
			continue
		}
		id, err := strconv.Atoi(strings.TrimSuffix(name, filepath.Ext(name)))
		if err != nil {
			continue
		}
		if id > 10000 {
			doomed = append(doomed, filepath.Join(imageDir, name))
		}
	}

	go func() {
		for _, p := range doomed {
			os.Remove(p)
		}
	}()
}

func isLogin(u User) bool {
	return u.ID != 0
}

func getCSRFToken(r *http.Request) string {
	session := getSession(r)
	csrfToken, ok := session.Values["csrf_token"]
	if !ok {
		return ""
	}
	return csrfToken.(string)
}

func secureRandomStr(b int) string {
	k := make([]byte, b)
	if _, err := crand.Read(k); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", k)
}

func getTemplPath(filename string) string {
	return path.Join("templates", filename)
}

// テンプレートは毎リクエストparseすると純粋にCPUを食うだけなので、
// 起動時に一度だけparseして使い回す。
// parse済みTemplateのExecuteは並行実行して安全。
var (
	tmplLogin       *template.Template
	tmplRegister    *template.Template
	tmplIndex       *template.Template
	tmplUser        *template.Template
	tmplPosts       *template.Template
	tmplPostID      *template.Template
	tmplAdminBanned *template.Template
)

func initTemplates() {
	fmap := template.FuncMap{
		"imageURL": imageURL,
	}
	tmplLogin = template.Must(template.ParseFiles(
		getTemplPath("layout.html"),
		getTemplPath("login.html")))
	tmplRegister = template.Must(template.ParseFiles(
		getTemplPath("layout.html"),
		getTemplPath("register.html")))
	tmplIndex = template.Must(template.New("layout.html").Funcs(fmap).ParseFiles(
		getTemplPath("layout.html"),
		getTemplPath("index.html"),
		getTemplPath("posts.html"),
		getTemplPath("post.html")))
	tmplUser = template.Must(template.New("layout.html").Funcs(fmap).ParseFiles(
		getTemplPath("layout.html"),
		getTemplPath("user.html"),
		getTemplPath("posts.html"),
		getTemplPath("post.html")))
	tmplPosts = template.Must(template.New("posts.html").Funcs(fmap).ParseFiles(
		getTemplPath("posts.html"),
		getTemplPath("post.html")))
	tmplPostID = template.Must(template.New("layout.html").Funcs(fmap).ParseFiles(
		getTemplPath("layout.html"),
		getTemplPath("post_id.html"),
		getTemplPath("post.html")))
	tmplAdminBanned = template.Must(template.ParseFiles(
		getTemplPath("layout.html"),
		getTemplPath("banned.html")))
}

func getInitialize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dbInitialize(ctx)
	cleanupImageFiles()
	w.WriteHeader(http.StatusOK)
}

func getLogin(w http.ResponseWriter, r *http.Request) {
	me := getSessionUser(r)

	if isLogin(me) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	tmplLogin.Execute(w, struct {
		Me    User
		Flash string
	}{me, getFlash(w, r, "notice")})
}

func postLogin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if isLogin(getSessionUser(r)) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	u := tryLogin(ctx, r.FormValue("account_name"), r.FormValue("password"))

	if u != nil {
		session := getSession(r)
		session.Values["user_id"] = u.ID
		session.Values["csrf_token"] = secureRandomStr(16)
		session.Save(r, w)

		http.Redirect(w, r, "/", http.StatusFound)
	} else {
		session := getSession(r)
		session.Values["notice"] = "アカウント名かパスワードが間違っています"
		session.Save(r, w)

		http.Redirect(w, r, "/login", http.StatusFound)
	}
}

func getRegister(w http.ResponseWriter, r *http.Request) {
	if isLogin(getSessionUser(r)) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	tmplRegister.Execute(w, struct {
		Me    User
		Flash string
	}{User{}, getFlash(w, r, "notice")})
}

func postRegister(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if isLogin(getSessionUser(r)) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	accountName, password := r.FormValue("account_name"), r.FormValue("password")

	validated := validateUser(accountName, password)
	if !validated {
		session := getSession(r)
		session.Values["notice"] = "アカウント名は3文字以上、パスワードは6文字以上である必要があります"
		session.Save(r, w)

		http.Redirect(w, r, "/register", http.StatusFound)
		return
	}

	exists := 0
	// ユーザーが存在しない場合はエラーになるのでエラーチェックはしない
	db.GetContext(ctx, &exists, "SELECT 1 FROM users WHERE `account_name` = ?", accountName)

	if exists == 1 {
		session := getSession(r)
		session.Values["notice"] = "アカウント名がすでに使われています"
		session.Save(r, w)

		http.Redirect(w, r, "/register", http.StatusFound)
		return
	}

	passhash := calculatePasshash(ctx, accountName, password)
	query := "INSERT INTO `users` (`account_name`, `passhash`) VALUES (?,?)"
	result, err := db.ExecContext(ctx, query, accountName, passhash)
	if err != nil {
		log.Print(err)
		return
	}

	session := getSession(r)
	uid, err := result.LastInsertId()
	if err != nil {
		log.Print(err)
		return
	}
	// セッションを張る前にキャッシュへ入れる。
	// 直後の GET / で getSessionUser が引くので、ここが遅れると未ログイン扱いになる。
	// Passhash を必ず入れること。入れ忘れると、登録直後にそのアカウントで
	// ログインしようとしたときにキャッシュ側の空文字と比較して必ず失敗する。
	putUserCache(User{
		ID: int(uid), AccountName: accountName, Passhash: passhash,
		Authority: 0, DelFlg: 0,
	})

	session.Values["user_id"] = uid
	session.Values["csrf_token"] = secureRandomStr(16)
	session.Save(r, w)

	http.Redirect(w, r, "/", http.StatusFound)
}

func getLogout(w http.ResponseWriter, r *http.Request) {
	session := getSession(r)
	delete(session.Values, "user_id")
	session.Options = &sessions.Options{MaxAge: -1}
	session.Save(r, w)

	http.Redirect(w, r, "/", http.StatusFound)
}

func getIndex(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := getSessionUser(r)

	results := []Post{}

	// makePosts は「del_flg=0 のユーザーの投稿を先頭から20件」しか使わないのに、
	// 元の実装は posts 全件(1万行)を毎回取得していた。
	// 同じ絞り込みをSQL側でやってLIMITする。取れる結果は完全に同じ。
	err := db.SelectContext(ctx, &results,
		// STRAIGHT_JOIN で posts を駆動表に固定する。
		// 素の JOIN だとオプティマイザが users(1222行)を全スキャンして
		// posts 9961行を結合してから全件ソートする計画を選び、1回20msかかっていた。
		// posts を idx_created_at の逆順スキャンにすると20行取った時点で打ち切れる(0.1ms)。
		"SELECT p.`id`, p.`user_id`, p.`body`, p.`mime`, p.`created_at`"+
			" FROM `posts` p STRAIGHT_JOIN `users` u ON p.`user_id` = u.`id`"+
			" WHERE u.`del_flg` = 0"+
			" ORDER BY p.`created_at` DESC LIMIT ?", postsPerPage)
	if err != nil {
		log.Print(err)
		return
	}

	posts, err := makePosts(ctx, results, getCSRFToken(r), false)
	if err != nil {
		log.Print(err)
		return
	}

	tmplIndex.Execute(w, struct {
		PostsHTML template.HTML
		Me        User
		CSRFToken string
		Flash     string
	}{renderPosts(posts), me, getCSRFToken(r), getFlash(w, r, "notice")})
}

func getAccountName(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountName := r.PathValue("accountName")
	user := User{}

	if cu, ok := cachedUserByAccount(accountName); ok && cu.DelFlg == 0 {
		user = cu
	} else if ok && cu.DelFlg != 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	} else if err := db.GetContext(ctx, &user,
		"SELECT * FROM `users` WHERE `account_name` = ? AND `del_flg` = 0", accountName); err != nil {
		log.Print(err)
		return
	} else {
		putUserCache(user)
	}

	var err error

	if user.ID == 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	results := []Post{}

	// この user は del_flg=0 が確定しているので makePosts の絞り込みは全件通る。
	// よって LIMIT 20 を付けても結果は変わらない。
	err = db.SelectContext(ctx, &results,
		"SELECT `id`, `user_id`, `body`, `mime`, `created_at` FROM `posts`"+
			" WHERE `user_id` = ? ORDER BY `created_at` DESC LIMIT ?", user.ID, postsPerPage)
	if err != nil {
		log.Print(err)
		return
	}

	posts, err := makePosts(ctx, results, getCSRFToken(r), false)
	if err != nil {
		log.Print(err)
		return
	}

	commentCount := 0
	err = db.GetContext(ctx, &commentCount, "SELECT COUNT(*) AS count FROM `comments` WHERE `user_id` = ?", user.ID)
	if err != nil {
		log.Print(err)
		return
	}

	// 元の実装は投稿IDを全部引いてきて件数を数え、さらにそのIDを並べた
	// 巨大な IN (...) を組み立てていた（クエリ長が最大1.19MBに達していた）。
	// どちらもSQL側で数えれば済む。
	postCount := 0
	err = db.GetContext(ctx, &postCount, "SELECT COUNT(*) FROM `posts` WHERE `user_id` = ?", user.ID)
	if err != nil {
		log.Print(err)
		return
	}

	commentedCount := 0
	err = db.GetContext(ctx, &commentedCount,
		"SELECT COUNT(*) FROM `comments` c JOIN `posts` p ON c.`post_id` = p.`id`"+
			" WHERE p.`user_id` = ?", user.ID)
	if err != nil {
		log.Print(err)
		return
	}

	me := getSessionUser(r)

	tmplUser.Execute(w, struct {
		PostsHTML      template.HTML
		User           User
		PostCount      int
		CommentCount   int
		CommentedCount int
		Me             User
	}{renderPosts(posts), user, postCount, commentCount, commentedCount, me})
}

func getPosts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		log.Print(err)
		return
	}
	maxCreatedAt := m.Get("max_created_at")
	if maxCreatedAt == "" {
		return
	}

	t, err := time.Parse(ISO8601Format, maxCreatedAt)
	if err != nil {
		log.Print(err)
		return
	}

	results := []Post{}
	// getIndex と同じ理由でJOIN+LIMITにする
	err = db.SelectContext(ctx, &results,
		// getIndex と同じ理由で STRAIGHT_JOIN
		"SELECT p.`id`, p.`user_id`, p.`body`, p.`mime`, p.`created_at`"+
			" FROM `posts` p STRAIGHT_JOIN `users` u ON p.`user_id` = u.`id`"+
			" WHERE u.`del_flg` = 0 AND p.`created_at` <= ?"+
			" ORDER BY p.`created_at` DESC LIMIT ?", t.Format(ISO8601Format), postsPerPage)
	if err != nil {
		log.Print(err)
		return
	}

	posts, err := makePosts(ctx, results, getCSRFToken(r), false)
	if err != nil {
		log.Print(err)
		return
	}

	if len(posts) == 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	// このハンドラは posts.html だけを返すので、手書きの結果をそのまま書く。
	b := renderPostsBytes(posts)
	if verifyRender {
		var want bytes.Buffer
		if err := tmplPosts.Execute(&want, posts); err != nil {
			logRenderMismatch("template execute failed: " + err.Error())
		} else if want.String() != string(b) {
			logRenderMismatch(firstDiff(want.String(), string(b)))
		}
	}
	w.Write(b)
	releasePostsBuf(b)
}

func getPostsID(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pidStr := r.PathValue("id")
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	results := []Post{}
	// SELECT * にすると imgdata(mediumblob, 平均320KB) まで読んでしまう。
	// 画像はファイル配信に切り替えたのでこのハンドラでは一切使わない。
	// 必要な列だけ取る。
	err = db.SelectContext(ctx, &results,
		"SELECT `id`, `user_id`, `body`, `mime`, `created_at` FROM `posts` WHERE `id` = ?", pid)
	if err != nil {
		log.Print(err)
		return
	}

	posts, err := makePosts(ctx, results, getCSRFToken(r), true)
	if err != nil {
		log.Print(err)
		return
	}

	if len(posts) == 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	p := posts[0]

	me := getSessionUser(r)

	tmplPostID.Execute(w, struct {
		Post Post
		Me   User
	}{p, me})
}

func postIndex(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := getSessionUser(r)
	if !isLogin(me) {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}

	if r.FormValue("csrf_token") != getCSRFToken(r) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		session := getSession(r)
		session.Values["notice"] = "画像が必須です"
		session.Save(r, w)

		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	mime := ""
	if file != nil {
		// 投稿のContent-Typeからファイルのタイプを決定する
		contentType := header.Header["Content-Type"][0]
		if strings.Contains(contentType, "jpeg") {
			mime = "image/jpeg"
		} else if strings.Contains(contentType, "png") {
			mime = "image/png"
		} else if strings.Contains(contentType, "gif") {
			mime = "image/gif"
		} else {
			session := getSession(r)
			session.Values["notice"] = "投稿できる画像形式はjpgとpngとgifだけです"
			session.Save(r, w)

			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
	}

	filedata, err := io.ReadAll(file)
	if err != nil {
		log.Print(err)
		return
	}

	if len(filedata) > UploadLimit {
		session := getSession(r)
		session.Values["notice"] = "ファイルサイズが大きすぎます"
		session.Save(r, w)

		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	// imgdata はDBに入れない。画像の実体は public/image/ のファイルが正で、
	// nginx が直接配信する（アプリもDBも読まない）。
	//   - INSERT のたびに平均320KBのBLOBを書いており、DB時間の12.7%を占めていた
	//   - DELETE してもInnoDBの表領域は縮まないので、ベンチのたびにディスクが増え続けた
	// レギュレーションの「書き込まれたデータは再起動後にも取得できること」は
	// ファイルがディスク上に残ることで満たす。
	// INSERT と画像ファイルの作成をトランザクションで囲む。
	//
	// 先に INSERT をコミットしてからファイルを書くと、その隙間に
	// 別のリクエストが GET / で新着投稿を見つけて画像を取りに来る。
	// そのときファイルはまだ無く、nginx の try_files が外れてアプリに落ちるが、
	// imgdata はDBに入れていないので404を返してしまう。
	// 実測でこれが「静的ファイルが正しくありません (GET /image/14170.png)」という
	// ベンチ失敗になった（アクセスログ上、同じ秒に404が2回出たあと200になっていた）。
	//
	// コミットを画像ファイル作成のあとにすれば、投稿が見えるようになった時点で
	// 必ずファイルが存在する。ファイル作成に失敗したらロールバックして
	// 「画像の無い投稿」を残さない。
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		log.Print(err)
		return
	}
	defer tx.Rollback() //nolint:errcheck // コミット済みなら no-op

	query := "INSERT INTO `posts` (`user_id`, `mime`, `imgdata`, `body`) VALUES (?,?,'',?)"
	result, err := tx.ExecContext(
		ctx,
		query,
		me.ID,
		mime,
		r.FormValue("body"),
	)
	if err != nil {
		log.Print(err)
		return
	}

	pid, err := result.LastInsertId()
	if err != nil {
		log.Print(err)
		return
	}

	if err := saveImageFile(int(pid), mime, filedata); err != nil {
		log.Print(err)
		return
	}

	if err := tx.Commit(); err != nil {
		log.Print(err)
		return
	}

	http.Redirect(w, r, "/posts/"+strconv.FormatInt(pid, 10), http.StatusFound)
}

func getImage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pidStr := r.PathValue("id")
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	// 通常はnginxの try_files がファイルを直接返すのでここには来ない。
	// 来るのは「まだ書き出されていない画像」だけなので、DBから復元してファイルを作り、
	// 次回以降はnginxが返せるようにする。
	post := Post{}
	err = db.GetContext(ctx, &post, "SELECT `id`, `mime`, `imgdata` FROM `posts` WHERE `id` = ?", pid)
	if err != nil {
		log.Print(err)
		w.WriteHeader(http.StatusNotFound)
		return
	}

	ext := r.PathValue("ext")

	if ext == "jpg" && post.Mime == "image/jpeg" ||
		ext == "png" && post.Mime == "image/png" ||
		ext == "gif" && post.Mime == "image/gif" {
		// 新規投稿は imgdata を空で入れるので、ここに来るのは
		// 「初期データなのにまだファイル化されていない画像」だけ。
		// 空を200で返すと中身の違う画像を返したことになるので404にする。
		if len(post.Imgdata) == 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := saveImageFile(post.ID, post.Mime, post.Imgdata); err != nil {
			log.Print(err)
		}
		w.Header().Set("Content-Type", post.Mime)
		_, err := w.Write(post.Imgdata)
		if err != nil {
			log.Print(err)
			return
		}
		return
	}

	w.WriteHeader(http.StatusNotFound)
}

func postComment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := getSessionUser(r)
	if !isLogin(me) {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}

	if r.FormValue("csrf_token") != getCSRFToken(r) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}

	postID, err := strconv.Atoi(r.FormValue("post_id"))
	if err != nil {
		log.Print("post_idは整数のみです")
		return
	}

	query := "INSERT INTO `comments` (`post_id`, `user_id`, `comment`) VALUES (?,?,?)"
	_, err = db.ExecContext(ctx, query, postID, me.ID, r.FormValue("comment"))
	if err != nil {
		log.Print(err)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/posts/%d", postID), http.StatusFound)
}

func getAdminBanned(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := getSessionUser(r)
	if !isLogin(me) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	if me.Authority == 0 {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	users := []User{}
	err := db.SelectContext(ctx, &users, "SELECT * FROM `users` WHERE `authority` = 0 AND `del_flg` = 0 ORDER BY `created_at` DESC")
	if err != nil {
		log.Print(err)
		return
	}

	tmplAdminBanned.Execute(w, struct {
		Users     []User
		Me        User
		CSRFToken string
	}{users, me, getCSRFToken(r)})
}

func postAdminBanned(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := getSessionUser(r)
	if !isLogin(me) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	if me.Authority == 0 {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	if r.FormValue("csrf_token") != getCSRFToken(r) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}

	query := "UPDATE `users` SET `del_flg` = ? WHERE `id` = ?"

	err := r.ParseForm()
	if err != nil {
		log.Print(err)
		return
	}

	for _, id := range r.Form["uid[]"] {
		db.ExecContext(ctx, query, 1, id)
		if n, err := strconv.Atoi(id); err == nil {
			banUserCache(n)
		}
	}

	http.Redirect(w, r, "/admin/banned", http.StatusFound)
}

func main() {
	initTemplates()

	host := os.Getenv("ISUCONP_DB_HOST")
	if host == "" {
		host = "localhost"
	}
	port := os.Getenv("ISUCONP_DB_PORT")
	if port == "" {
		port = "3306"
	}
	_, err := strconv.Atoi(port)
	if err != nil {
		log.Fatalf("Failed to read DB port number from an environment variable ISUCONP_DB_PORT.\nError: %s", err.Error())
	}
	user := os.Getenv("ISUCONP_DB_USER")
	if user == "" {
		user = "root"
	}
	password := os.Getenv("ISUCONP_DB_PASSWORD")
	dbname := os.Getenv("ISUCONP_DB_NAME")
	if dbname == "" {
		dbname = "isuconp"
	}

	cfg := mysql.NewConfig()
	cfg.User = user
	cfg.Passwd = password
	cfg.Net = "tcp"
	cfg.Addr = fmt.Sprintf("%s:%s", host, port)
	cfg.DBName = dbname
	cfg.Params = map[string]string{
		"charset": "utf8mb4",
		// プリペアドステートメントをやめてクライアント側で値を埋め込む。
		// スロークエリログ上 ADMIN PREPARE が 111,256回/60秒 でDB時間の10.5%を
		// 占めていた。database/sql は Query のたびに PREPARE -> EXECUTE -> CLOSE の
		// 3往復をするため、1クエリあたり最低3回のラウンドトリップになっていた。
		// interpolateParams=true なら1往復で済む。
		// 値のエスケープはドライバが行うので、SQLインジェクションの経路は増えない。
		"interpolateParams": "true",
	}
	cfg.ParseTime = true
	cfg.Loc = time.Local
	dsn := cfg.FormatDSN()

	db, err = sqlx.Open("mysql", dsn)
	if err != nil {
		log.Fatalf("Failed to connect to DB: %s.", err.Error())
	}
	defer db.Close()

	// database/sql の MaxIdleConns 既定は 2 しかないため、同時実行数が増えると
	// 接続をその都度張り直していた（Connections=46,121 に対して
	// Max_used_connections=30。つまりほぼ全部が使い捨て）。
	// MySQL 側の max_connections は 151 なので、その内側に収まる値にする。
	db.SetMaxOpenConns(96)
	db.SetMaxIdleConns(96)
	// 接続の寿命は切らない。60秒しか走らないベンチで張り直す理由がない。
	db.SetConnMaxLifetime(0)

	// 起動時のユーザーキャッシュ読み込みは **失敗してもプロセスを落とさない**。
	//
	// サーバー再起動直後は isu-go が mysql より先に起動しうる。ここで log.Fatal すると
	// サービスが落ちたまま復帰せず、再起動後にアプリが上がらない = スコア0になる。
	// 実際に再起動試験で
	//   failed to load users: dial tcp 127.0.0.1:3306: connect: connection refused
	// を踏んで isu-go が failed のままになった。
	//
	// キャッシュが空でも cachedUserByID のミス時にDBへフォールバックするので正しく動く。
	// さらにベンチは必ず GET /initialize から始まり、そこで全件読み直す。
	if err := reloadUserCache(context.Background()); err != nil {
		log.Printf("initial user cache load failed (continuing; filled lazily and on /initialize): %s", err)
	}

	// pprof は競技対象のポート(8080)とは別の localhost:6060 で出す。
	// 外からは触れないし、アプリのURI/レスポンスも変えないのでレギュレーションに触れない。
	// 使い方: ベンチを回している最中に ./tools/analyze/pprof.sh を実行する。
	go func() {
		log.Println(http.ListenAndServe("localhost:6060", nil))
	}()

	r := chi.NewRouter()

	r.Get("/initialize", getInitialize)
	r.Get("/login", getLogin)
	r.Post("/login", postLogin)
	r.Get("/register", getRegister)
	r.Post("/register", postRegister)
	r.Get("/logout", getLogout)
	r.Get("/", getIndex)
	r.Get("/posts", getPosts)
	r.Get("/posts/{id}", getPostsID)
	r.Post("/", postIndex)
	r.Get("/image/{id}.{ext}", getImage)
	r.Post("/comment", postComment)
	r.Get("/admin/banned", getAdminBanned)
	r.Post("/admin/banned", postAdminBanned)
	r.Get(`/@{accountName:[0-9a-zA-Z_]+}`, getAccountName)
	r.Mount("/", http.FileServer(http.Dir("../public")))

	log.Fatal(http.ListenAndServe(":8080", r))
}
