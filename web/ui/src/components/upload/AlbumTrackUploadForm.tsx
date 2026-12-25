import React, { useState } from 'react';
import { UploadCloud } from 'lucide-react';
import { useToast } from '../../contexts/ToastContext';
import { isAbortError, useFormUpload } from '../../hooks/useFormUpload';
import UploadActions from './UploadActions';
import { AUDIO_ACCEPT, isAudioFile } from '../../utils/upload';

interface AlbumTrackUploadFormProps {
  onUploadSuccess?: () => void;
  onCancel?: () => void;
  albumId: number;
  isBatch?: boolean;
}

// 专辑上传的响应体 { count, failed }；不是这个形状时两项都没有
const parseUploadSummary = (body: string): { count?: number; failed?: number } => {
  try {
    return JSON.parse(body) ?? {};
  } catch {
    return {};
  }
};

const AlbumTrackUploadForm: React.FC<AlbumTrackUploadFormProps> = ({ 
  onUploadSuccess, 
  onCancel, 
  albumId, 
  isBatch = false 
}) => {
  const { addToast } = useToast();
  
  const [selectedFiles, setSelectedFiles] = useState<File[]>([]);
  const upload = useFormUpload();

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

    const formData = new FormData();
    
    // 添加音频文件
    for (const file of selectedFiles) {
      formData.append('files', file);
    }

    formData.append('albumId', albumId.toString());

    try {
      const response = await upload.send('/api/albums/upload-tracks', formData);
      if (!response.ok) {
        throw new Error('上传失败');
      }

      // 部分文件处理失败时服务端仍回 200，failed 是没加进专辑的文件数；响应体读不出来也按成功提示
      const { count, failed } = parseUploadSummary(response.body);
      if (failed) {
        addToast({ type: 'warning', message: `已上传 ${count} 首，${failed} 首处理失败`, duration: 5000 });
      } else {
        addToast({ type: 'success', message: '歌曲上传成功', duration: 3000 });
      }
      setSelectedFiles([]);
      onUploadSuccess?.();
    } catch (error) {
      if (isAbortError(error)) {
        // 只可能在文件传完之前被取消（传完后“取消”禁用）：服务端收不到完整的表单，什么也不建
        addToast({ type: 'info', message: '已取消上传', duration: 3000 });
        return;
      }
      console.error('Error uploading tracks:', error);
      addToast({ type: 'error', message: '上传失败', duration: 3000 });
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

      <UploadActions
        phase={upload.phase}
        progress={upload.progress}
        canUpload={selectedFiles.length > 0}
        onUpload={handleUpload}
        onCancel={() => {
          upload.abort();
          onCancel?.();
        }}
      />
    </div>
  );
};

export default AlbumTrackUploadForm; 