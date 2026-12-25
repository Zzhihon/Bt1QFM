import { lazy, Suspense } from 'react';
import { BrowserRouter as Router, Routes, Route, Navigate } from 'react-router-dom';
import Navbar from './components/layout/Navbar';
import LoginForm from './components/auth/LoginForm';
import RegisterForm from './components/auth/RegisterForm';
import MusicLibraryView from './components/views/MusicLibraryView';
import Player from './components/player/Player';
import { useAuth } from './contexts/AuthContext';
import { Loader2 } from 'lucide-react';

// 部署前缀只在 vite.config.ts 的 base 里写一次（BASE_URL 是 "/1qfm/"）。react-router 的 basename 不能带结尾的 /：
// 带了的话访问不带斜杠的 /1qfm 匹配不上（stripBasename 按 "/1qfm/" 前缀比较）
const ROUTER_BASENAME = import.meta.env.BASE_URL.replace(/\/$/, '') || '/';

// 首屏（登录页、登录后默认落地的音乐库）静态打包；其余视图按路由懒加载，不进首屏主包
const SettingsView = lazy(() => import('./components/views/SettingsView'));
const ProfileView = lazy(() => import('./components/views/ProfileView'));
const AlbumsView = lazy(() => import('./components/views/AlbumsView'));
const AlbumDetailView = lazy(() => import('./components/views/AlbumDetailView'));
const BotView = lazy(() => import('./components/views/BotView'));
const AnnouncementManageView = lazy(() => import('./components/views/AnnouncementManageView'));
const Collections = lazy(() => import('./components/Collections'));
const RoomView = lazy(() => import('./components/room/RoomView'));
const LyricView = lazy(() => import('./components/views/LyricView'));

const ViewLoading = () => (
  <div className="flex justify-center py-16">
    <Loader2 className="h-8 w-8 text-cyber-primary animate-spin" />
  </div>
);

function App() {
  const { currentUser, isLoading: authIsLoading } = useAuth();

  if (authIsLoading) {
    return (
      <div className="min-h-screen bg-cyber-bg flex flex-col items-center justify-center">
        <Loader2 className="h-16 w-16 text-cyber-primary animate-spin" />
        <p className="text-cyber-secondary mt-4 text-xl">Initializing System...</p>
      </div>
    );
  }

  return (
    <Router basename={ROUTER_BASENAME}>
      <div className="min-h-screen bg-cyber-bg flex flex-col">
        <Navbar />
        <main className="flex-grow container mx-auto px-0 py-0 md:px-4 md:py-4">
          <Suspense fallback={<ViewLoading />}>
          <Routes>
            <Route path="/login" element={!currentUser ? <LoginForm /> : <Navigate to="/music-library" />} />
            <Route path="/register" element={!currentUser ? <RegisterForm /> : <Navigate to="/music-library" />} />
            <Route path="/settings" element={currentUser ? <SettingsView /> : <Navigate to="/login" />} />
            <Route path="/profile" element={currentUser ? <ProfileView /> : <Navigate to="/login" />} />
            <Route path="/music-library" element={currentUser ? <MusicLibraryView /> : <Navigate to="/login" />} />
            <Route path="/albums" element={currentUser ? <AlbumsView /> : <Navigate to="/login" />} />
            <Route path="/album/:id" element={currentUser ? <AlbumDetailView /> : <Navigate to="/login" />} />
            <Route path="/bot" element={currentUser ? <BotView /> : <Navigate to="/login" />} />
            <Route path="/collections" element={currentUser ? <Collections /> : <Navigate to="/login" />} />
            <Route path="/room" element={currentUser ? <RoomView /> : <Navigate to="/login" />} />
            <Route path="/announcements" element={currentUser ? <AnnouncementManageView /> : <Navigate to="/login" />} />
            <Route path="/lyric/:id" element={currentUser ? <LyricView /> : <Navigate to="/login" />} />
            <Route path="/" element={<Navigate to={currentUser ? "/music-library" : "/login"} />} />
            {/* 没有这条路由时，未知地址（如旧的 /album/:id/edit）主区域一片空白 */}
            <Route path="*" element={<Navigate to="/" replace />} />
          </Routes>
          </Suspense>
        </main>
        {currentUser && <Player />}
      </div>
    </Router>
  );
}

export default App;