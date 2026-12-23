package agent

import (
	"regexp"
	"strings"
)

// 模型在回复末尾用 <search_music>歌名 歌手</search_music> 请求搜歌（见 MusicAgentSystemPrompt）
const searchTagOpen = "<search_music>"

var searchMusicPattern = regexp.MustCompile(`(?s)<search_music>(.*?)</search_music>`) // 搜索词里可能有换行

// Reply 把模型的流式回复整理成用户看到的文本：搜歌标签不出现在里面。
// 标签可能被拆在几段里，所以可能是标签开头的结尾部分先扣下，等后面的内容到了再定；
// 一旦出现标签开头，其后的内容等回复结束后由 Finish 统一处理。
type Reply struct {
	raw     strings.Builder
	shown   int  // raw 的前 shown 个字节已经交给用户，其中不含标签的任何部分
	tagSeen bool // raw[shown:] 以标签开头
}

// Add 收下一段回复，返回现在可以给用户看的部分（可能为空）
func (r *Reply) Add(chunk string) string {
	r.raw.WriteString(chunk)
	if r.tagSeen {
		return ""
	}
	raw := r.raw.String()
	end := len(raw) - tagPrefixSuffixLen(raw)
	if i := strings.Index(raw[r.shown:], searchTagOpen); i >= 0 {
		end = r.shown + i
		r.tagSeen = true
	}
	visible := raw[r.shown:end]
	r.shown = end
	return visible
}

// Finish 在回复结束后调用：返回还没给用户看的部分（去掉标签）与第一个标签里的搜索词（没有标签时为空）
func (r *Reply) Finish() (rest, query string) {
	raw := r.raw.String()
	rest = searchMusicPattern.ReplaceAllString(raw[r.shown:], "")
	r.shown = len(raw)
	if m := searchMusicPattern.FindStringSubmatch(raw); m != nil {
		query = strings.TrimSpace(m[1])
	}
	return rest, query
}

// Text 是用户已经看到的回复（去掉首尾空白），存进聊天记录的就是它：Finish 之后是去掉标签的完整回复，
// 流中途失败时是已经发出的部分（不含扣下的、可能是半截标签的内容）
func (r *Reply) Text() string {
	return strings.TrimSpace(searchMusicPattern.ReplaceAllString(r.raw.String()[:r.shown], ""))
}

// tagPrefixSuffixLen 返回 s 的最长后缀长度，这个后缀是标签开头的真前缀（可能是被拆开的标签）
func tagPrefixSuffixLen(s string) int {
	for n := min(len(s), len(searchTagOpen)-1); n > 0; n-- {
		if strings.HasSuffix(s, searchTagOpen[:n]) {
			return n
		}
	}
	return 0
}
