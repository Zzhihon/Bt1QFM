// 播放器条上随进度变化的部分：进度条与时间。它们单独订阅播放进度（播放时每秒变化数次），
// 播放器条的其余部分只在歌曲、播放状态等变化时渲染。
import React, { useCallback, useEffect, useRef, useState } from 'react';
import { usePlayer } from '../../contexts/PlayerContext';
import { usePlayerProgress } from '../../contexts/playerProgress';

const formatPlaybackTime = (seconds: number) => {
  if (!Number.isFinite(seconds)) return '0:00';
  const min = Math.floor(seconds / 60);
  const sec = Math.floor(seconds % 60);
  return `${min}:${sec < 10 ? '0' + sec : sec}`;
};

const VARIANTS = {
  mobile: { bar: 'h-3', handle: 'w-4 h-4' },
  desktop: { bar: 'h-2 mb-2.5', handle: 'w-3 h-3' },
};

const KEY_STEP_SECONDS = 5;

// 进度条：按下即跳转，按住拖动时持续跳转（进度由 seekTo 立即更新，不必等下一次 timeupdate）；
// 聚焦后 ←/→ 跳 5 秒，Home/End 跳到开头/结尾。移动端与桌面端各渲染一个实例，各自量自己的宽度
export const ProgressBar: React.FC<{ variant: keyof typeof VARIANTS }> = ({ variant }) => {
  const { seekTo } = usePlayer();
  const { currentTime, duration } = usePlayerProgress();
  const barRef = useRef<HTMLDivElement>(null);
  const [isDragging, setIsDragging] = useState(false);

  const seekToClientX = useCallback((clientX: number) => {
    const rect = barRef.current?.getBoundingClientRect();
    if (!rect || !rect.width || !duration) return;
    const percent = Math.min(Math.max(0, clientX - rect.left), rect.width) / rect.width;
    seekTo(percent * duration);
  }, [seekTo, duration]);

  useEffect(() => {
    if (!isDragging) return;
    const onMouseMove = (e: MouseEvent) => seekToClientX(e.clientX);
    const onTouchMove = (e: TouchEvent) => {
      e.preventDefault();
      seekToClientX(e.touches[0].clientX);
    };
    const stopDragging = () => setIsDragging(false);
    document.addEventListener('mousemove', onMouseMove);
    document.addEventListener('mouseup', stopDragging);
    document.addEventListener('touchmove', onTouchMove, { passive: false });
    document.addEventListener('touchend', stopDragging);
    document.addEventListener('touchcancel', stopDragging);
    return () => {
      document.removeEventListener('mousemove', onMouseMove);
      document.removeEventListener('mouseup', stopDragging);
      document.removeEventListener('touchmove', onTouchMove);
      document.removeEventListener('touchend', stopDragging);
      document.removeEventListener('touchcancel', stopDragging);
    };
  }, [isDragging, seekToClientX]);

  const startDragging = (clientX: number) => {
    setIsDragging(true);
    seekToClientX(clientX);
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (!duration) return;
    const targets: Record<string, number> = {
      ArrowLeft: currentTime - KEY_STEP_SECONDS,
      ArrowRight: currentTime + KEY_STEP_SECONDS,
      Home: 0,
      End: duration,
    };
    if (!(e.key in targets)) return;
    e.preventDefault();
    seekTo(targets[e.key]);
  };

  const percent = duration ? Math.min(100, (currentTime / duration) * 100) : 0;
  const styles = VARIANTS[variant];

  return (
    <div
      ref={barRef}
      role="slider"
      tabIndex={0}
      aria-label="播放进度"
      aria-valuemin={0}
      aria-valuemax={Math.round(duration)}
      aria-valuenow={Math.round(currentTime)}
      aria-valuetext={`${formatPlaybackTime(currentTime)} / ${formatPlaybackTime(duration)}`}
      className={`w-full ${styles.bar} bg-cyber-bg rounded-full cursor-pointer relative overflow-hidden group touch-none focus:outline-none focus-visible:ring-2 focus-visible:ring-cyber-primary`}
      onMouseDown={(e) => {
        e.preventDefault();
        startDragging(e.clientX);
      }}
      // React 把 touchstart 注册为 passive，不能 preventDefault；页面滚动由 touch-none（touch-action: none）阻止
      onTouchStart={(e) => startDragging(e.touches[0].clientX)}
      onKeyDown={handleKeyDown}
    >
      <div
        className="h-full bg-gradient-to-r from-cyber-primary to-cyber-secondary rounded-full relative transition-all duration-150 ease-out"
        style={{ width: `${percent}%` }}
      >
        <div
          className={`absolute right-0 top-1/2 -translate-y-1/2 ${styles.handle} bg-cyber-primary rounded-full shadow-lg shadow-cyber-primary/50 transition-all duration-200 ${
            isDragging ? 'scale-125' : 'scale-100 group-hover:scale-110'
          }`}
        ></div>
      </div>

      {variant === 'desktop' && isDragging && (
        <div
          className="absolute -top-10 bg-cyber-bg-darker border border-cyber-primary rounded px-2 py-1 text-xs text-cyber-text pointer-events-none transform -translate-x-1/2 z-10"
          style={{ left: `${percent}%` }}
        >
          {formatPlaybackTime(currentTime)}
        </div>
      )}
    </div>
  );
};

// 当前时间与总时长；separator 为空时两段各占一端（配合 justify-between）
export const PlaybackTime: React.FC<{ className?: string; separator?: string }> = ({ className, separator }) => {
  const { currentTime, duration } = usePlayerProgress();
  return (
    <div className={className}>
      <span>{formatPlaybackTime(currentTime)}</span>
      {separator}
      <span>{formatPlaybackTime(duration)}</span>
    </div>
  );
};
