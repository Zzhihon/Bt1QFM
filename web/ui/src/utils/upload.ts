/** 封面可用的图片类型：服务端按文件内容只收这四种位图（server/cover_image.go 的 coverImageExt），SVG 能带脚本，不收 */
const COVER_IMAGE_TYPES = ['image/jpeg', 'image/png', 'image/gif', 'image/webp'];

/** 封面选择框的 accept；只是提示，用户可以在文件对话框里切到“所有文件”，选中后还要用 isCoverImage 检查 */
export const COVER_IMAGE_ACCEPT = COVER_IMAGE_TYPES.join(',');

/** 选中的文件不是封面可用的类型时给用户的提示 */
export const COVER_IMAGE_HINT = '封面只支持 JPEG、PNG、GIF、WebP 图片';

/** 浏览器按扩展名给出的类型是不是服务端收的封面类型（服务端另按内容判断） */
export const isCoverImage = (file: File): boolean => COVER_IMAGE_TYPES.includes(file.type);
