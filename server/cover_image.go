package server

import (
	"io"
	"net/http"

	"github.com/google/uuid"
)

// maxCoverFileSize 是一张封面的上限（曲库上传附带的封面与单独上传的封面）
const maxCoverFileSize = 10 << 20

// coverImageExt 是可以当封面的图片类型（按文件内容判断）与存储时的扩展名。
// 只收位图：SVG 能带脚本，若按 image/svg+xml 返回，打开封面地址就会在本站执行、读走登录令牌。
// 前端两个封面选择框的 accept 与这里一致（web/ui/src/utils/upload.ts）
var coverImageExt = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// sniffCoverImage 按文件内容判断封面类型：上传请求里的 Content-Type 与文件名都由客户端填写，不可信。
// 不是 coverImageExt 里的类型时返回 ""。读完把文件指针放回开头，留给随后的上传
func sniffCoverImage(file io.ReadSeeker) (string, error) {
	head := make([]byte, 512) // http.DetectContentType 最多看前 512 字节
	n, err := io.ReadFull(file, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	contentType := http.DetectContentType(head[:n])
	if _, ok := coverImageExt[contentType]; !ok {
		return "", nil
	}
	return contentType, nil
}

// newCoverObject 给一张新上传的封面取 MinIO 对象路径与对外的 /static/ 地址，扩展名按 sniffCoverImage 判断出的类型。
// 每次上传一个新名字：原来按歌手、专辑、标题取名，又滤掉了全部非 ASCII 字符，
// 中文元数据的封面都叫 _-__-_ 之类，后传的覆盖先传的，旧曲目与专辑显示的是别人的封面
func newCoverObject(contentType string) (objectPath, servePath string) {
	objectPath = coverObjectPrefix + uuid.NewString() + coverImageExt[contentType]
	return objectPath, "/static/" + objectPath
}

// coverObjectPrefix 是封面在 MinIO 里的前缀，也是 /static 唯一对外提供的前缀
const coverObjectPrefix = "covers/"
