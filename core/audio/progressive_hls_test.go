package audio

import (
	"strings"
	"testing"

	"Bt1QFM/model"
)

func playlistSegments(m3u8 string) []string {
	var segs []string
	for _, line := range strings.Split(m3u8, "\n") {
		if strings.HasSuffix(line, ".ts") {
			segs = append(segs, line)
		}
	}
	return segs
}

// 回归：worker 并行登记分片，曾把 0、2、3 这样带空洞的集合直接写进 EVENT 播放列表。
func TestProgressivePlaylistOnlyListsContiguousPrefix(t *testing.T) {
	s := NewProgressiveHLSManager().CreateState(model.StreamKey{ID: "42", Netease: true}, 4)
	for _, idx := range []int{0, 2, 3} {
		s.AddSegment(idx, 4)
	}

	got := playlistSegments(s.GenerateM3U8())
	if want := []string{"/streams/netease/42/segment_000.ts"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("播放列表分片 = %v, want %v", got, want)
	}
	if s.GetCompletedSegmentCount() != 1 || s.HasEnoughSegmentsToPlay() {
		t.Fatal("空洞之后的分片不应计入可播放分片数")
	}

	s.AddSegment(1, 4)
	if got := playlistSegments(s.GenerateM3U8()); len(got) != 4 {
		t.Fatalf("空洞补齐后应输出 4 个分片，实际 %v", got)
	}
	if !s.HasEnoughSegmentsToPlay() {
		t.Fatal("连续 4 个分片应可开始播放")
	}
}

func TestProgressivePlaylistTypeAndEndList(t *testing.T) {
	s := NewProgressiveHLSManager().CreateState(model.StreamKey{ID: "7"}, 4)
	s.AddSegment(0, 4)
	s.AddSegment(1, 4)

	live := s.GenerateM3U8()
	if !strings.Contains(live, "#EXT-X-PLAYLIST-TYPE:EVENT\n") || strings.Contains(live, "#EXT-X-ENDLIST") {
		t.Fatalf("转码中应为 EVENT 且无 ENDLIST：\n%s", live)
	}
	if !strings.Contains(live, "/streams/7/segment_001.ts\n") {
		t.Fatalf("本地歌曲分片 URL 前缀错误：\n%s", live)
	}

	s.MarkComplete(6.5)
	done := s.GenerateM3U8()
	if !strings.Contains(done, "#EXT-X-PLAYLIST-TYPE:VOD\n") || !strings.HasSuffix(done, "#EXT-X-ENDLIST\n") {
		t.Fatalf("转码完成应为 VOD 且以 ENDLIST 结尾：\n%s", done)
	}
	// 最后一个分片按总时长修正：6.5 - 4 = 2.5
	if !strings.Contains(done, "#EXTINF:4.000000,\n/streams/7/segment_000.ts\n#EXTINF:2.500000,\n/streams/7/segment_001.ts\n") {
		t.Fatalf("分片时长错误：\n%s", done)
	}
	if s.IsProcessing() {
		t.Fatal("转码完成后的状态错误")
	}
}

// 转码中至少要 2 个连续分片才开始播放；转码完成后哪怕只有 1 个分片（短音频）也可以播放。
func TestCompletedShortStreamIsPlayable(t *testing.T) {
	s := NewProgressiveHLSManager().CreateState(model.StreamKey{ID: "short", Netease: true}, 4)
	s.AddSegment(0, 3)
	if s.HasEnoughSegmentsToPlay() {
		t.Fatal("转码中只有 1 个分片时不应开始播放")
	}
	s.MarkComplete(3)
	if !s.HasEnoughSegmentsToPlay() {
		t.Fatal("转码完成的单分片短音频应可播放")
	}
}
