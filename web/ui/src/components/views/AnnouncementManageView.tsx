import React, { useState, useEffect } from 'react';
import { Plus, Trash2, Calendar, Tag, AlertCircle, BarChart3, Edit3 } from 'lucide-react';
import type { Announcement, CreateAnnouncementRequest } from '../../types/announcement';
import { announcementApi } from '../../api/announcement';

const emptyForm: CreateAnnouncementRequest = { title: '', content: '', version: '', type: 'info' };

interface AnnouncementDialogProps {
  editing: Announcement | null; // null：发布新公告
  form: CreateAnnouncementRequest;
  onChange: (form: CreateAnnouncementRequest) => void;
  error: string | null;
  saving: boolean;
  onSubmit: () => void;
  onClose: () => void;
}

// 发布与编辑公告共用的弹窗。原来是复制出来的两份，提交按钮在 </form> 外面直接绑 onClick：
// 浏览器不按 required 校验，出错时横幅显示在页面上、被遮罩盖住，弹窗里什么也不出现
const AnnouncementDialog: React.FC<AnnouncementDialogProps> = ({ editing, form, onChange, error, saving, onSubmit, onClose }) => {
  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    onSubmit();
  };
  const field = 'w-full p-3 bg-cyber-bg border-2 border-cyber-primary/30 rounded-lg text-cyber-text focus:border-cyber-primary outline-none';
  const submitText = editing ? (saving ? '更新中...' : '更新公告') : (saving ? '发布中...' : '发布公告');

  return (
    <div className="fixed inset-0 bg-black/50 flex justify-center items-center z-50" onClick={onClose}>
      <div className="bg-cyber-bg-darker border-2 border-cyber-primary rounded-lg w-[90%] max-w-2xl max-h-[80vh] overflow-hidden" onClick={e => e.stopPropagation()}>
        <div className="p-6 border-b border-cyber-primary/30">
          <h3 className="text-xl font-bold text-cyber-text">{editing ? '编辑公告' : '发布新公告'}</h3>
          {editing && <p className="text-sm text-cyber-secondary mt-1">ID: {editing.id}</p>}
        </div>
        <form onSubmit={submit}>
          <div className="p-6 space-y-4 max-h-96 overflow-y-auto">
            <div>
              <label className="block text-cyber-text font-medium mb-2">标题 *</label>
              <input
                type="text"
                value={form.title}
                onChange={e => onChange({ ...form, title: e.target.value })}
                className={field}
                placeholder="请输入公告标题"
                required
              />
            </div>

            <div className="grid grid-cols-2 gap-4">
              <div>
                <label className="block text-cyber-text font-medium mb-2">版本号 *</label>
                <input
                  type="text"
                  value={form.version}
                  onChange={e => onChange({ ...form, version: e.target.value })}
                  placeholder="例如: 1.2.0"
                  className={field}
                  required
                />
              </div>
              <div>
                <label className="block text-cyber-text font-medium mb-2">类型 *</label>
                <select
                  value={form.type}
                  onChange={e => onChange({ ...form, type: e.target.value as CreateAnnouncementRequest['type'] })}
                  className={field}
                  required
                >
                  <option value="info">信息</option>
                  <option value="success">成功</option>
                  <option value="warning">警告</option>
                  <option value="error">错误</option>
                </select>
              </div>
            </div>

            <div>
              <label className="block text-cyber-text font-medium mb-2">内容 *</label>
              <textarea
                value={form.content}
                onChange={e => onChange({ ...form, content: e.target.value })}
                rows={6}
                className={`${field} resize-none`}
                placeholder="请输入公告内容..."
                required
              />
            </div>
          </div>

          {error && (
            <div role="alert" className="mx-6 mb-4 p-3 bg-red-500/10 border border-red-500/30 rounded-lg flex items-center">
              <AlertCircle className="w-5 h-5 text-red-400 mr-3 flex-shrink-0" />
              <span className="text-red-400">{error}</span>
            </div>
          )}

          <div className="p-6 border-t border-cyber-primary/30 flex justify-end space-x-3">
            <button
              type="button"
              onClick={onClose}
              disabled={saving}
              className="px-4 py-2 text-cyber-secondary hover:text-cyber-text transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
            >
              取消
            </button>
            <button
              type="submit"
              disabled={saving}
              className="bg-cyber-primary hover:bg-cyber-hover-primary text-cyber-bg-darker px-6 py-2 rounded-lg font-semibold transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {submitText}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
};

const AnnouncementManageView: React.FC = () => {
  const [announcements, setAnnouncements] = useState<Announcement[]>([]);
  // 打开着的弹窗：editing 为 null 时是发布新公告
  const [dialog, setDialog] = useState<{ editing: Announcement | null } | null>(null);
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState<string | null>(null); // 弹窗里的错误；页面上的 error 只放加载与删除失败
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [success, setSuccess] = useState<string | null>(null);
  const [stats, setStats] = useState<any>(null);
  const [form, setForm] = useState<CreateAnnouncementRequest>(emptyForm);

  useEffect(() => {
    loadData();
  }, []);

  const loadData = async () => {
    await Promise.all([
      loadAnnouncements(),
      loadStats()
    ]);
  };

  const loadAnnouncements = async () => {
    try {
      setLoading(true);
      setError(null);
      const response = await announcementApi.getAnnouncements();
      if (response.success) {
        setAnnouncements(response.data);
      } else {
        throw new Error(response.message || '加载公告失败');
      }
    } catch (error) {
      console.error('加载公告失败:', error);
      setError(error instanceof Error ? error.message : '加载公告失败');
    } finally {
      setLoading(false);
    }
  };

  const loadStats = async () => {
    try {
      const response = await announcementApi.getStats();
      if (response.success) {
        setStats(response.data);
      }
    } catch (error) {
      console.error('加载统计信息失败:', error);
    }
  };

  // 成功提示 3 秒后消失
  const flashSuccess = (message: string) => {
    setSuccess(message);
    setTimeout(() => setSuccess(null), 3000);
  };

  // 发布或更新弹窗里的公告；失败时原因显示在弹窗里，弹窗与填好的内容都留着
  const save = async () => {
    if (!dialog) return;
    if (!form.title.trim() || !form.content.trim() || !form.version.trim()) {
      setFormError('请填写所有必需字段');
      return;
    }

    const { editing } = dialog;
    const failure = editing ? '更新公告失败' : '创建公告失败';
    setSaving(true);
    setFormError(null);
    setSuccess(null);

    try {
      const response = editing
        ? await announcementApi.updateAnnouncement(editing.id, form)
        : await announcementApi.createAnnouncement(form);
      if (!response.success) {
        throw new Error(response.message || failure);
      }
      setDialog(null);
      setForm(emptyForm);
      flashSuccess(editing ? '公告更新成功！' : '公告创建成功！');
      await loadData();
    } catch (error) {
      console.error(`${failure}:`, error);
      setFormError(error instanceof Error ? error.message : failure);
    } finally {
      setSaving(false);
    }
  };

  const deleteAnnouncement = async (id: string, title: string) => {
    if (!window.confirm(`确定要删除公告 "${title}" 吗？`)) return;

    try {
      setError(null);
      setSuccess(null);
      const response = await announcementApi.deleteAnnouncement(id);
      if (response.success) {
        flashSuccess('公告删除成功！');
        await loadData();
      } else {
        throw new Error(response.message || '删除公告失败');
      }
    } catch (error) {
      console.error('删除公告失败:', error);
      setError(error instanceof Error ? error.message : '删除公告失败');
    }
  };

  const startCreate = () => {
    setDialog({ editing: null });
    setFormError(null);
  };

  const startEdit = (announcement: Announcement) => {
    setForm({
      title: announcement.title,
      content: announcement.content,
      version: announcement.version,
      type: announcement.type
    });
    setDialog({ editing: announcement });
    setFormError(null);
    setError(null);
    setSuccess(null);
  };

  // 编辑时表单里是那条公告的内容，关掉就清空；发布新公告的草稿留着，下次打开接着写。
  // 保存途中不能关：关掉后失败原因无处显示，保存成功时的收尾还会关掉、清空随后打开的弹窗
  const closeDialog = () => {
    if (saving) return;
    if (dialog?.editing) setForm(emptyForm);
    setDialog(null);
    setFormError(null);
  };

  const getTypeText = (type: string) => {
    const typeMap = {
      info: '信息',
      success: '成功',
      warning: '警告',
      error: '错误'
    };
    return typeMap[type as keyof typeof typeMap] || type;
  };

  const getTypeStyle = (type: string) => {
    switch (type) {
      case 'info': return 'bg-blue-100 text-blue-800 border-blue-200';
      case 'success': return 'bg-green-100 text-green-800 border-green-200';
      case 'warning': return 'bg-yellow-100 text-yellow-800 border-yellow-200';
      case 'error': return 'bg-red-100 text-red-800 border-red-200';
      default: return 'bg-gray-100 text-gray-800 border-gray-200';
    }
  };

  const formatTime = (time: string) => {
    return new Date(time).toLocaleString('zh-CN');
  };

  if (loading) {
    return (
      <div className="p-6 max-w-6xl mx-auto">
        <div className="flex justify-center items-center py-16">
          <div className="animate-pulse text-cyber-secondary">正在加载公告数据...</div>
        </div>
      </div>
    );
  }

  return (
    <div className="p-6 max-w-6xl mx-auto pb-32">
      {/* 统计信息卡片 */}
      {stats && (
        <div className="mb-6 grid grid-cols-1 md:grid-cols-2 gap-4">
          <div className="bg-cyber-bg border-2 border-cyber-primary/30 rounded-lg p-4">
            <div className="flex items-center">
              <BarChart3 className="w-8 h-8 text-cyber-primary mr-3" />
              <div>
                <p className="text-cyber-secondary text-sm">总公告数</p>
                <p className="text-2xl font-bold text-cyber-text">{stats.total_announcements}</p>
              </div>
            </div>
          </div>
          <div className="bg-cyber-bg border-2 border-cyber-primary/30 rounded-lg p-4">
            <div className="flex items-center">
              <BarChart3 className="w-8 h-8 text-green-400 mr-3" />
              <div>
                <p className="text-cyber-secondary text-sm">活跃公告数</p>
                <p className="text-2xl font-bold text-cyber-text">{stats.active_announcements}</p>
              </div>
            </div>
          </div>
        </div>
      )}

      {/* 成功提示 */}
      {success && (
        <div className="mb-6 p-4 bg-green-500/10 border border-green-500/30 rounded-lg flex items-center">
          <div className="w-5 h-5 bg-green-400 rounded-full mr-3 flex-shrink-0"></div>
          <span className="text-green-400">{success}</span>
        </div>
      )}

      {/* 错误提示 */}
      {error && (
        <div className="mb-6 p-4 bg-red-500/10 border border-red-500/30 rounded-lg flex items-center">
          <AlertCircle className="w-5 h-5 text-red-400 mr-3 flex-shrink-0" />
          <span className="text-red-400">{error}</span>
          <button 
            onClick={() => setError(null)}
            className="ml-auto text-red-400 hover:text-red-300"
          >
            ×
          </button>
        </div>
      )}

      <div className="flex justify-between items-center mb-6 pb-4 border-b-2 border-cyber-primary/30">
        <h2 className="text-2xl font-bold text-cyber-text">公告管理</h2>
        <button
          onClick={startCreate}
          className="bg-cyber-primary hover:bg-cyber-hover-primary text-cyber-bg-darker px-4 py-2 rounded-lg font-semibold flex items-center transition-colors"
        >
          <Plus className="w-4 h-4 mr-2" />
          发布公告
        </button>
      </div>

      <div className="space-y-4">
        {(announcements?.length || 0) === 0 ? (
          <div className="text-center py-16">
            <div className="text-cyber-secondary mb-4">暂无公告</div>
            <button
              onClick={startCreate}
              className="bg-cyber-primary hover:bg-cyber-hover-primary text-cyber-bg-darker px-6 py-3 rounded-lg font-semibold transition-colors"
            >
              创建第一个公告
            </button>
          </div>
        ) : (
          (announcements || []).map(announcement => (
            <div key={announcement.id} className="bg-cyber-bg border-2 border-cyber-primary/30 rounded-lg overflow-hidden hover:border-cyber-primary/50 transition-colors">
              <div className="p-4 bg-cyber-primary/5 border-b border-cyber-primary/30 flex justify-between items-center">
                <h3 className="text-lg font-semibold text-cyber-text">{announcement.title}</h3>
                <div className="flex items-center space-x-2">
                  <span className="text-xs text-cyber-secondary bg-cyber-primary/10 px-2 py-1 rounded">
                    ID: {announcement.id.slice(0, 8)}...
                  </span>
                  <button
                    onClick={() => startEdit(announcement)}
                    className="text-cyber-primary hover:text-cyber-hover-primary p-2 rounded transition-colors"
                    title="编辑公告"
                  >
                    <Edit3 className="w-4 h-4" />
                  </button>
                  <button
                    onClick={() => deleteAnnouncement(announcement.id, announcement.title)}
                    className="text-red-400 hover:text-red-300 p-2 rounded transition-colors"
                    title="删除公告"
                  >
                    <Trash2 className="w-4 h-4" />
                  </button>
                </div>
              </div>
              <div className="p-4">
                <div className="flex flex-wrap gap-3 mb-4 text-sm">
                  <div className="flex items-center text-cyber-primary">
                    <Tag className="w-4 h-4 mr-1" />
                    版本 {announcement.version}
                  </div>
                  <div className={`px-2 py-1 rounded border ${getTypeStyle(announcement.type)}`}>
                    {getTypeText(announcement.type)}
                  </div>
                  <div className="flex items-center text-cyber-secondary">
                    <Calendar className="w-4 h-4 mr-1" />
                    {formatTime(announcement.createdAt)}
                  </div>
                </div>
                <div className="text-cyber-text leading-relaxed whitespace-pre-wrap">
                  {announcement.content}
                </div>
              </div>
            </div>
          ))
        )}
      </div>

      {dialog && (
        <AnnouncementDialog
          editing={dialog.editing}
          form={form}
          onChange={setForm}
          error={formError}
          saving={saving}
          onSubmit={save}
          onClose={closeDialog}
        />
      )}
    </div>
  );
};

export default AnnouncementManageView;
