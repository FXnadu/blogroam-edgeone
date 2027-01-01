// 临时联调种子：往目录库副本里塞 75 个博客，让 /blogs 在 limit=30 下有 3 页。
// 只为分页验收存在，验证完连目录一起删掉，不进仓库。
package main

import (
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./tmp_pageseed <db-path> [count]")
		os.Exit(1)
	}
	count := 950
	if len(os.Args) > 2 {
		if n, err := strconv.Atoi(os.Args[2]); err == nil && n > 0 {
			count = n
		}
	}
	db, err := sql.Open("sqlite", os.Args[1])
	if err != nil {
		panic(err)
	}
	defer db.Close()

	now := time.Now().Unix()
	tags := []string{"技术随笔", "Go", "读书"}
	for i := 1; i <= count; i++ {
		if _, err := db.Exec(`INSERT OR IGNORE INTO blogs
			(id, name, site_url, feed_url, status, description, last_success_at, created_at, blog_tags)
			VALUES (?, ?, ?, ?, 'normal', ?, ?, ?, ?)`,
			fmt.Sprintf("seed-%04d", i),
			fmt.Sprintf("演示博客 %04d", i),
			fmt.Sprintf("https://seed%04d.example.dev/", i),
			fmt.Sprintf("https://seed%04d.example.dev/feed.xml", i),
			fmt.Sprintf("第 %04d 号演示站点，用于目录分页联调。", i),
			now-int64(i)*3600, now, tags[i%3]); err != nil {
			panic(err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM blogs`).Scan(&n); err != nil {
		panic(err)
	}
	fmt.Println("blogs =", n)
}
