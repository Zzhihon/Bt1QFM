package server

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
)

// 上传音频的规则只有这一处，曲库上传（UploadTrackHandler）与专辑上传（UploadTracksToAlbumHandler）共用。
// 前端的名单在 web/ui/src/utils/upload.ts（AUDIO_EXTENSIONS），两边要一致。
// 原来有三套：曲库上传按客户端声明的 Content-Type 查（macOS 上的 .m4a 声明为 audio/x-m4a，被拒为 400），
// 专辑上传什么都不查（文本文件也建成曲目、回 count:1），前端两份判断按类型或扩展名放行。

const (
	// maxAudioFileSize 是单个音频文件的上限
	maxAudioFileSize = 100 << 20
	// maxConcurrentUploads 是同时处理的上传请求数（两个上传接口合计）
	maxConcurrentUploads = 5
)

// uploadSlots 限制同时处理的上传请求：解析表单要把文件写进临时文件，交给流处理器前还要再复制一份
var uploadSlots = make(chan struct{}, maxConcurrentUploads)

// acquireUploadSlot 占一个上传名额。满了回 503 并返回 false；占到时调用方处理完要调用 release
func acquireUploadSlot(w http.ResponseWriter) (release func(), ok bool) {
	select {
	case uploadSlots <- struct{}{}:
		return func() { <-uploadSlots }, true
	default:
		http.Error(w, "Server is busy, please try again later", http.StatusServiceUnavailable)
		return nil, false
	}
}

// audioSignatures 是可以上传的音频格式与按文件开头判断的方法。上传请求里的 Content-Type 与文件名都由客户端填写，不可信。
// 这里只挡掉明显不是音频的文件；内容损坏的音频由转码失败兜底（finishTrackStream 作废曲目）
var audioSignatures = []struct {
	format string
	match  func(head []byte) bool
}{
	{"mp3", func(head []byte) bool { return bytes.HasPrefix(head, []byte("ID3")) || isMPEGAudioFrame(head) }},
	{"aac", isADTSFrame},
	{"wav", func(head []byte) bool {
		return len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WAVE"
	}},
	{"flac", func(head []byte) bool { return bytes.HasPrefix(head, []byte("fLaC")) }},
	{"m4a", func(head []byte) bool { return len(head) >= 8 && string(head[4:8]) == "ftyp" }},
}

// isMPEGAudioFrame：11 位帧同步，layer 不为保留值，码率与采样率索引不为非法值
func isMPEGAudioFrame(head []byte) bool {
	if len(head) < 3 || head[0] != 0xFF || head[1]&0xE0 != 0xE0 {
		return false
	}
	layer, bitrate, sampleRate := (head[1]>>1)&0x3, head[2]>>4, (head[2]>>2)&0x3
	return layer != 0 && bitrate != 0xF && sampleRate != 0x3
}

// isADTSFrame：AAC 的 ADTS 帧头，12 位同步、layer 恒为 0，采样率索引小于 13
func isADTSFrame(head []byte) bool {
	if len(head) < 3 || head[0] != 0xFF || head[1]&0xF6 != 0xF0 {
		return false
	}
	return (head[2]>>2)&0xF < 13
}

// sniffAudio 按文件内容判断音频格式，不是 audioSignatures 里的格式时返回 ""。读完把文件指针放回开头，留给随后的转码
func sniffAudio(file io.ReadSeeker) (string, error) {
	head := make([]byte, 12)
	n, err := io.ReadFull(file, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	for _, sig := range audioSignatures {
		if sig.match(head[:n]) {
			return sig.format, nil
		}
	}
	return "", nil
}

// audioUploadProblem 检查一个上传的音频文件：不超过 maxAudioFileSize，内容是 audioSignatures 里的格式。
// 合格时返回 ""，否则返回给客户端的原因；读文件出错时返回 error
func audioUploadProblem(file io.ReadSeeker, size int64) (string, error) {
	if size > maxAudioFileSize {
		return fmt.Sprintf("File too large. Maximum size is %d MB", maxAudioFileSize>>20), nil
	}
	format, err := sniffAudio(file)
	if err != nil {
		return "", err
	}
	if format == "" {
		return "Invalid file type. Supported formats: MP3, WAV, FLAC, AAC, M4A.", nil
	}
	return "", nil
}
