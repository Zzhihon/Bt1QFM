import React, { useState } from 'react';
import { UploadCloud, Loader2, Image } from 'lucide-react';
import { useToast } from '../../contexts/ToastContext';
import { useAbortableUpload } from '../../hooks/useAbortableUpload';
import { AUDIO_ACCEPT, COVER_IMAGE_ACCEPT, COVER_IMAGE_HINT, isAudioFile, isCoverImage } from '../../utils/upload';

interface UploadFormProps {
  onUploadSuccess?: () => void;
  onCancel?: () => void;
}

interface TrackMetadata {
  title: string;
  artist: string;
  album: string;
  coverFile?: File | null;
}

// 曲库页上传单首歌曲；上传到专辑用 AlbumTrackUploadForm
const UploadForm: React.FC<UploadFormProps> = ({ onUploadSuccess, onCancel }) => {
  const { addToast } = useToast();
  
  const [selectedFiles, setSelectedFiles] = useState<File[]>([]);
  const [isUploading, setIsUploading] = useState(false);
  const upload = useAbortableUpload();
  const [trackMetadata, setTrackMetadata] = useState<TrackMetadata>({
    title: '',
    artist: '',
    album: '',
    coverFile: null
  });

  // 处理文件选择
  const handleFileSelect = (e: React.ChangeEvent<HTMLInputElement>) => {
    const files = e.target.files;
    if (!files || files.length === 0) return;

    const validFiles = Array.from(files).filter(file => {
      if (!isAudioFile(file)) {
        addToast({ type: 'error', message: `不支持的文件类型: ${file.name}`, duration: 3000 });
        return false;
      }
      return true;
    });

    setSelectedFiles(validFiles);
    
    // 如果是单个文件，尝试从文件名中提取标题
    if (validFiles.length === 1) {
      const fileName = validFiles[0].name;
      const title = fileName.substring(0, fileName.lastIndexOf('.'));
      setTrackMetadata(prev => ({ ...prev, title }));
    }
  };

  // 处理封面选择
  const handleCoverSelect = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (file) {
      if (!isCoverImage(file)) {
        addToast({ type: 'error', message: COVER_IMAGE_HINT, duration: 3000 });
        return;
      }
      setTrackMetadata(prev => ({ ...prev, coverFile: file }));
    }
  };

  // 处理上传
  const handleUpload = async () => {
    if (selectedFiles.length === 0) return;
    
    setIsUploading(true);
    const signal = upload.begin();
    const formData = new FormData();
    
    // 添加音频文件
    for (const file of selectedFiles) {
      formData.append('trackFile', file);
    }

    // 添加元数据
    formData.append('title', trackMetadata.title);
    formData.append('artist', trackMetadata.artist);
    formData.append('album', trackMetadata.album);

    // 添加封面文件（如果有）
    if (trackMetadata.coverFile) {
      formData.append('coverFile', trackMetadata.coverFile);
    }

    try {
      const response = await fetch('/api/upload', {
        method: 'POST',
        body: formData,
        signal
      });

      if (!response.ok) {
        throw new Error('上传失败');
      }

      // 响应到了就是上传成功：不读响应体（用不上），这之后点取消也不会把成功当成取消
      addToast({ type: 'success', message: '歌曲上传成功', duration: 3000 });
      setSelectedFiles([]);
      setTrackMetadata({
        title: '',
        artist: '',
        album: '',
        coverFile: null
      });
      onUploadSuccess?.();
    } catch (error) {
      if (signal.aborted) {
        // 中止时请求还没回来：文件若已传完，服务端照样处理完、收下这首歌，前端分不清。
        // 照实提示，并照上传成功时一样让父组件重取列表，收下了就能看到，不用再传一份
        addToast({ type: 'info', message: '已取消上传；已经传完的文件服务端可能仍会保存', duration: 5000 });
        onUploadSuccess?.();
        return;
      }
      console.error('Error uploading tracks:', error);
      addToast({ type: 'error', message: '上传失败', duration: 3000 });
    } finally {
      setIsUploading(false);
    }
  };

  return (
    <div className="bg-cyber-bg-darker p-6 rounded-lg border-2 border-cyber-primary">
      <h2 className="text-2xl font-bold text-cyber-primary mb-4">上传歌曲</h2>
      <div className="space-y-4">
        {/* 文件上传区域 */}
        <div className="border-2 border-dashed border-cyber-secondary rounded-lg p-4">
          <input
            type="file"
            accept={AUDIO_ACCEPT}
            onChange={handleFileSelect}
            className="hidden"
            id="track-upload"
          />
          <label
            htmlFor="track-upload"
            className="flex flex-col items-center justify-center cursor-pointer"
          >
            <UploadCloud className="w-12 h-12 text-cyber-primary mb-2" />
            <span className="text-cyber-secondary">
              {selectedFiles.length > 0
                ? `已选择 ${selectedFiles.length} 个文件`
                : '点击或拖拽文件到此处'}
            </span>
          </label>
        </div>

        {/* 元数据表单 */}
        <div className="space-y-4">
          <div>
            <label className="block text-cyber-secondary mb-2">歌曲标题</label>
            <input
              type="text"
              value={trackMetadata.title}
              onChange={(e) => setTrackMetadata(prev => ({ ...prev, title: e.target.value }))}
              className="w-full p-2 bg-cyber-bg border-2 border-cyber-secondary rounded text-cyber-text"
              required
            />
          </div>
          <div>
            <label className="block text-cyber-secondary mb-2">艺术家</label>
            <input
              type="text"
              value={trackMetadata.artist}
              onChange={(e) => setTrackMetadata(prev => ({ ...prev, artist: e.target.value }))}
              className="w-full p-2 bg-cyber-bg border-2 border-cyber-secondary rounded text-cyber-text"
            />
          </div>
          <div>
            <label className="block text-cyber-secondary mb-2">专辑</label>
            <input
              type="text"
              value={trackMetadata.album}
              onChange={(e) => setTrackMetadata(prev => ({ ...prev, album: e.target.value }))}
              className="w-full p-2 bg-cyber-bg border-2 border-cyber-secondary rounded text-cyber-text"
            />
          </div>
          <div>
            <label className="block text-cyber-secondary mb-2">封面图片</label>
            <div className="flex items-center space-x-4">
              <input
                type="file"
                accept={COVER_IMAGE_ACCEPT}
                onChange={handleCoverSelect}
                className="hidden"
                id="cover-upload"
              />
              <label
                htmlFor="cover-upload"
                className="flex items-center px-4 py-2 bg-cyber-secondary text-cyber-bg-darker rounded cursor-pointer hover:bg-cyber-hover-secondary transition-colors"
              >
                <Image className="mr-2 h-5 w-5" />
                {trackMetadata.coverFile ? '更换封面' : '选择封面'}
              </label>
              {trackMetadata.coverFile && (
                <span className="text-cyber-text">
                  {trackMetadata.coverFile.name}
                </span>
              )}
            </div>
          </div>
        </div>

        {/* 已选文件列表 */}
        {selectedFiles.length > 0 && (
          <div className="space-y-2">
            {selectedFiles.map((file, index) => (
              <div key={index} className="flex items-center justify-between text-sm text-cyber-secondary">
                <span className="truncate">{file.name}</span>
                <span>{Math.round(file.size / 1024)} KB</span>
              </div>
            ))}
          </div>
        )}

        {/* 操作按钮 */}
        <div className="flex justify-end space-x-4">
          <button
            onClick={() => {
              upload.abort();
              onCancel?.();
            }}
            className="px-4 py-2 bg-cyber-bg text-cyber-secondary rounded hover:bg-cyber-hover-secondary transition-colors"
          >
            取消
          </button>
          <button
            onClick={handleUpload}
            disabled={isUploading || selectedFiles.length === 0 || !trackMetadata.title}
            className={`px-4 py-2 bg-cyber-primary text-cyber-bg-darker rounded hover:bg-cyber-hover-primary transition-colors ${
              (isUploading || selectedFiles.length === 0 || !trackMetadata.title) ? 'opacity-50 cursor-not-allowed' : ''
            }`}
          >
            {isUploading ? (
              <>
                <Loader2 className="inline-block animate-spin mr-2" />
                上传中...
              </>
            ) : '上传'}
          </button>
        </div>
      </div>
    </div>
  );
};

export default UploadForm; 