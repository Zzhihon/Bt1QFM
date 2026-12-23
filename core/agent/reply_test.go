package agent

import (
	"strings"
	"testing"
)

// 标签不论被拆在哪几段里，用户看到的文本都不含标签的任何部分，拼起来就是去掉标签后的回复
func TestReplyHoldsBackSearchTagWhereverChunksSplit(t *testing.T) {
	const full = "推荐你听 <search_music>稻香 周杰伦</search_music>，祝你开心"
	const want = "推荐你听 ，祝你开心"
	for i := 0; i <= len(full); i++ {
		for j := i; j <= len(full); j++ {
			var r Reply
			var shown strings.Builder
			for _, chunk := range []string{full[:i], full[i:j], full[j:]} {
				visible := r.Add(chunk)
				if strings.Contains(visible, "<") {
					t.Fatalf("拆成 [%d:%d] 时，流中发给用户的 %q 含有标签的一部分", i, j, visible)
				}
				shown.WriteString(visible)
			}
			rest, query := r.Finish()
			shown.WriteString(rest)
			if shown.String() != want || query != "稻香 周杰伦" {
				t.Fatalf("拆成 [%d:%d] 时，用户看到 %q、搜索词 %q；应为 %q、%q", i, j, shown.String(), query, want, "稻香 周杰伦")
			}
		}
	}
}

func TestReplyWithoutCompleteTag(t *testing.T) {
	for _, tc := range []struct {
		name, full, flushed string // flushed：回复结束前已经发给用户的部分
	}{
		{"没有标签", "你好呀", "你好呀"},
		{"不是标签的尖括号照常发出", "1<2，<b>粗体</b>", "1<2，<b>粗体</b>"},
		{"结尾像标签开头的部分等到结束才发出", "看这里 <sea", "看这里 "},
		{"没有闭合的标签原样留给用户", "听这首<search_music>稻香", "听这首"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r Reply
			if got := r.Add(tc.full); got != tc.flushed {
				t.Fatalf("流中发出 %q，应为 %q", got, tc.flushed)
			}
			rest, query := r.Finish()
			if tc.flushed+rest != tc.full || query != "" {
				t.Fatalf("结束时补发 %q、搜索词 %q；应补发 %q、没有搜索词", rest, query, strings.TrimPrefix(tc.full, tc.flushed))
			}
		})
	}
}

// 搜索词里有换行（模型偶尔这样写）也要识别：标签不留给用户，搜索词照原样（只去掉首尾空白）
func TestReplySearchTagSpanningLines(t *testing.T) {
	var r Reply
	shown := r.Add("好的！<search_music>稻香\n周杰伦</search_music>")
	rest, query := r.Finish()
	if shown+rest != "好的！" || query != "稻香\n周杰伦" {
		t.Fatalf("用户看到 %q、搜索词 %q", shown+rest, query)
	}
}

// Text 是用户已经看到的回复：Finish 之后是去掉标签与首尾空白的完整回复；
// 回复中途失败、没有 Finish 时，是已经发出的部分，不含扣下的半截标签
func TestReplyText(t *testing.T) {
	var done Reply
	done.Add(" 好的！<search_music>晴天</search_music>\n")
	done.Finish()
	if got := done.Text(); got != "好的！" {
		t.Fatalf("Finish 之后 Text() = %q，应为 %q", got, "好的！")
	}

	var broken Reply
	broken.Add("先说一句 <search_mu")
	if got := broken.Text(); got != "先说一句" {
		t.Fatalf("没有 Finish 时 Text() = %q，应为 %q", got, "先说一句")
	}
}
