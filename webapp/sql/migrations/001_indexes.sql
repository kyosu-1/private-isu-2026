-- 計測根拠: measurements/20260820-221049/slow.txt
--   DB総実行時間 638秒のうち 91% が comments.post_id の検索。
--   インデックスが無く毎回 97,660行（=comments全件）を走査していた。
--
--   #1 419s(65.6%) SELECT * FROM comments WHERE post_id=? ORDER BY created_at DESC LIMIT 3
--   #2 161s(25.3%) SELECT COUNT(*) FROM comments WHERE post_id=?
--   #3  36s( 5.7%) SELECT * FROM comments WHERE post_id=? ORDER BY created_at DESC

ALTER TABLE `comments` ADD INDEX `idx_post_id_created_at` (`post_id`, `created_at`);

-- /@<user> の「コメント数」で使う
--   SELECT COUNT(*) FROM comments WHERE user_id=?
ALTER TABLE `comments` ADD INDEX `idx_user_id` (`user_id`);

-- GET / と GET /posts の一覧
--   SELECT ... FROM posts ORDER BY created_at DESC
--   SELECT ... FROM posts WHERE created_at <= ? ORDER BY created_at DESC
ALTER TABLE `posts` ADD INDEX `idx_created_at` (`created_at`);

-- /@<user> の投稿一覧
--   SELECT ... FROM posts WHERE user_id=? ORDER BY created_at DESC
ALTER TABLE `posts` ADD INDEX `idx_user_id_created_at` (`user_id`, `created_at`);
