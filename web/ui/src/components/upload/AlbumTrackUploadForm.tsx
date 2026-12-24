import React, { useState } from 'react';
import { UploadCloud, Loader2 } from 'lucide-react';
import { useToast } from '../../contexts/ToastContext';
import { useAbortableUpload } from '../../hooks/useAbortableUpload';
import { AUDIO_ACCEPT, isAudioFile } from '../../utils/upload';

interface AlbumTrackUploadFormProps {
  onUploadSuccess?: () => void;
  onCancel?: () => void;
  albumId: number;
  isBatch?: boolean;
}

const AlbumTrackUploadForm: React.FC<AlbumTrackUploadFormProps> = ({ 
  onUploadSuccess, 
  onCancel, 
  albumId, 
  isBatch = false 
}) => {
  const { addToast } = useToast();
  
  const [selectedFiles, setSelectedFiles] = useState<File[]>([]);
  const [isUploading, setIsUploading] = useState(false);
  const upload = useAbortableUpload();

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
  };

  // 处理上传
  const handleUpload = async () => {
    if (selectedFiles.length === 0) return;
    
    setIsUploading(true);
    const signal = upload.begin();
    const formData = new FormData();
    
    // 添加音频文件
    for (const file of selectedFiles) {
      formData.append('files', file);
    }

    formData.append('albumId', albumId.toString());

    try {
      const response = await fetch('/api/albums/upload-tracks', {
        method: 'POST',
        body: formData,
        signal
      });

      if (!response.ok) {
        throw new Error('上传失败');
      }

      // 部分文件处理失败时服务端仍回 200，failed 是没加进专辑的文件数。
      // 响应到了就是上传成功：读响应体时点了取消（读不出来）也按成功提示，不当成取消
      const { count, failed } = (await response.json().catch(() => ({}))) as { count?: number; failed?: number };
      if (failed) {
        addToast({ type: 'warning', message: `已上传 ${count} 首，${failed} 首处理失败`, duration: 5000 });
      } else {
        addToast({ type: 'success', message: '歌曲上传成功', duration: 3000 });
      }
      setSelectedFiles([]);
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
    <div className="space-y-4">
      {/* 文件上传区域 */}
      <div className="border-2 border-dashed border-cyber-secondary rounded-lg p-4">
        <input
          type="file"
          multiple={isBatch}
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
              : isBatch ? '点击或拖拽多个文件到此处' : '点击或拖拽文件到此处'}
          </span>
        </label>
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
          disabled={isUploading || selectedFiles.length === 0}
          className={`px-4 py-2 bg-cyber-primary text-cyber-bg-darker rounded hover:bg-cyber-hover-primary transition-colors ${
            (isUploading || selectedFiles.length === 0) ? 'opacity-50 cursor-not-allowed' : ''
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
  );
};

export default AlbumTrackUploadForm; 