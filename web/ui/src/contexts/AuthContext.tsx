import React, { createContext, useCallback, useContext, useState, useEffect, ReactNode } from 'react';
import { User } from '../types';
import { getSessionToken, setSessionToken } from '../utils/authInterceptor';
import { responseErrorMessage } from '../utils/http';

interface AuthContextType {
  currentUser: User | null;
  authToken: string | null;
  isLoading: boolean;
  login: (usernameOrEmail: string, password: string) => Promise<void>;
  logout: () => void;
  register: (username: string, email: string, password: string, phone?: string) => Promise<void>;
  /** 重新取一次登录用户的资料，更新 currentUser 与 localStorage 里的副本 */
  refreshUser: () => Promise<void>;
}

const AuthContext = createContext<AuthContextType | undefined>(undefined);

export const AuthProvider: React.FC<{ children: ReactNode }> = ({ children }) => {
  const [currentUser, setCurrentUser] = useState<User | null>(null);
  const [authToken, setAuthToken] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState<boolean>(true);

  useEffect(() => {
    // Try to load user and token from localStorage on initial load
    try {
      const storedUser = localStorage.getItem('currentUser');
      const storedToken = localStorage.getItem('authToken');
      if (storedUser && storedToken) {
        setCurrentUser(JSON.parse(storedUser));
        setAuthToken(storedToken);
        setSessionToken(storedToken);
      }
    } catch (error) {
      console.error("Error loading auth data from localStorage", error);
      localStorage.removeItem('currentUser');
      localStorage.removeItem('authToken');
      setSessionToken(null);
    }
    setIsLoading(false);
  }, []);

  // 登录与注册都换回令牌与用户：失败时以服务端的错误文字抛出，由表单显示。
  // 不改 isLoading：它只表示启动时恢复登录态，置真会让 App 卸下整个路由，表单连同它的错误提示一起没了
  const authenticate = async (path: string, body: object, fallbackError: string) => {
    const response = await fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
    if (!response.ok) {
      throw new Error(await responseErrorMessage(response, fallbackError));
    }
    const { token, user } = await response.json();
    localStorage.setItem('currentUser', JSON.stringify(user));
    localStorage.setItem('authToken', token);
    setCurrentUser(user);
    setAuthToken(token);
    setSessionToken(token);
    // 之后的跳转交由调用方处理，以便在有路径前缀时正常工作
  };

  const login = (usernameOrEmail: string, password: string) =>
    authenticate('/api/auth/login', { username: usernameOrEmail, password }, 'Login failed');

  const register = (username: string, email: string, password: string, phone?: string) =>
    authenticate('/api/auth/register', { username, email, password, phone }, 'Registration failed');

  // 显示资料的页面打开时与改资料之后调用：顶栏、设置页、收藏页都读 currentUser，改完处处一致。
  // 原来三个页面各取一次、各存一份，改资料后顶栏显示旧邮箱、手机号直到重新登录。
  // 失败时只记日志、沿用已有的副本；请求期间登出或换了账号（本页令牌变了）时丢弃结果
  const refreshUser = useCallback(async () => {
    const token = getSessionToken();
    if (!token) return;
    try {
      const response = await fetch('/api/user/profile');
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const result = await response.json();
      if (!result.success || !result.data) throw new Error('响应里没有用户资料');
      if (getSessionToken() !== token) return;
      const fresh = JSON.stringify(result.data);
      localStorage.setItem('currentUser', fresh);
      // 资料没变就留着原来的对象：依赖 currentUser 的 effect 不重跑。原来每次打开设置、资料、收藏页
      // 都换成一个新对象，播放器随之重取一次个人播放列表，房间的连接函数也跟着重建
      setCurrentUser((prev) => (JSON.stringify(prev) === fresh ? prev : result.data));
    } catch (error) {
      console.error('刷新用户资料失败:', error);
    }
  }, []);

  const logout = () => {
    // 清除状态和存储
    setCurrentUser(null);
    setAuthToken(null);
    setSessionToken(null);
    localStorage.removeItem('currentUser');
    localStorage.removeItem('authToken');
    
    // 登出后的跳转交由调用方处理，兼容带有前缀的部署环境
  };

  return (
    <AuthContext.Provider value={{ currentUser, authToken, isLoading, login, logout, register, refreshUser }}>
      {children}
    </AuthContext.Provider>
  );
};

export const useAuth = (): AuthContextType => {
  const context = useContext(AuthContext);
  if (context === undefined) {
    throw new Error('useAuth must be used within an AuthProvider');
  }
  return context;
}; 