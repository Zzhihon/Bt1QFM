import React, { createContext, useContext, useState, useEffect, ReactNode } from 'react';
import { User } from '../types';
import { setSessionToken } from '../utils/authInterceptor';

interface AuthContextType {
  currentUser: User | null;
  authToken: string | null;
  isLoading: boolean;
  login: (usernameOrEmail: string, password: string) => Promise<void>;
  logout: () => void;
  register: (username: string, email: string, password: string, phone?: string) => Promise<void>;
  // Future: add function to check auth status, refresh token, etc.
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
      throw new Error((await response.text()) || fallbackError);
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
    <AuthContext.Provider value={{ currentUser, authToken, isLoading, login, logout, register }}>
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