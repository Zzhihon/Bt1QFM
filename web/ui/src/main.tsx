import React from 'react'
import ReactDOM from 'react-dom/client'
import App from './App.tsx'
import './index.css'
import { AuthProvider } from './contexts/AuthContext.tsx';
import { PlayerProvider } from './contexts/PlayerContext.tsx';
import { ToastProvider } from './contexts/ToastContext.tsx';
import { RoomProvider } from './contexts/RoomContext.tsx';
import { installAuthInterceptor } from './utils/authInterceptor';
import { applyTheme, storedTheme } from './utils/theme';

// 渲染前用上保存的主题
applyTheme(storedTheme());

// 渲染前接管 fetch：之后的请求都带上令牌，401 统一跳到登录页
installAuthInterceptor();

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <AuthProvider>
      <ToastProvider>
        <PlayerProvider>
          <RoomProvider>
            <App />
          </RoomProvider>
        </PlayerProvider>
      </ToastProvider>
    </AuthProvider>
  </React.StrictMode>,
) 