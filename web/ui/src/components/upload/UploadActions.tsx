import React from 'react';
import { Loader2 } from 'lucide-react';
import type { UploadPhase } from '../../hooks/useFormUpload';

interface UploadActionsProps {
  phase: UploadPhase;
  progress: number; // 0～1
  canUpload: boolean; // 选好了文件、填好了必填项
  onUpload: () => void;
  onCancel: () => void;
}

// 上传表单底部的“取消”“上传”两个按钮（曲库上传与专辑上传共用）。
// 文件传完、等服务端处理时“取消”禁用：这时中止拦不住服务端保存
const UploadActions: React.FC<UploadActionsProps> = ({ phase, progress, canUpload, onUpload, onCancel }) => {
  const busy = phase !== 'idle';
  const processing = phase === 'processing';
  return (
    <div className="flex justify-end space-x-4">
      <button
        onClick={onCancel}
        disabled={processing}
        title={processing ? '文件已传完，服务端正在处理，取消不了' : undefined}
        className="px-4 py-2 bg-cyber-bg text-cyber-secondary rounded hover:bg-cyber-hover-secondary transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
      >
        取消
      </button>
      <button
        onClick={onUpload}
        disabled={busy || !canUpload}
        className={`px-4 py-2 bg-cyber-primary text-cyber-bg-darker rounded hover:bg-cyber-hover-primary transition-colors ${
          (busy || !canUpload) ? 'opacity-50 cursor-not-allowed' : ''
        }`}
      >
        {busy ? (
          <>
            <Loader2 className="inline-block animate-spin mr-2" />
            {processing ? '服务端处理中…' : `上传中 ${Math.round(progress * 100)}%`}
          </>
        ) : '上传'}
      </button>
    </div>
  );
};

export default UploadActions;
