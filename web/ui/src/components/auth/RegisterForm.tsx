import React, { useState } from 'react';
import { useAuth } from '../../contexts/AuthContext';
import { useNavigate } from 'react-router-dom';
import { USER_FIELD_MAX_LENGTH } from '../../utils/userFields';

const RegisterForm: React.FC = () => {
  const { register } = useAuth();
  const navigate = useNavigate();
  const [username, setUsername] = useState('');
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [phone, setPhone] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    setIsLoading(true);
    try {
      // 注册成功即已登录（服务端随注册返回令牌），与登录一样进曲库页。
      // 首尾的空白去掉再交给服务端：用户名、邮箱带首尾空白会被拒绝（登录按原样找人）
      await register(username.trim(), email.trim(), password, phone.trim() || undefined);
      navigate('/music-library');
    } catch (err: any) {
      setError(err.message || 'Registration failed. Please try again.');
    } finally {
      setIsLoading(false);
    }
  };

  return (
    <div className="min-h-[calc(100vh-150px)] flex flex-col items-center justify-center bg-cyber-bg p-4">
      <div className="w-full max-w-md p-8 space-y-6 bg-cyber-bg-darker shadow-2xl rounded-lg border-2 border-cyber-secondary">
        <h2 className="text-3xl font-bold text-center text-cyber-secondary animate-pulse">Create Account</h2>
        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <label htmlFor="usernameReg" className="block text-sm font-medium text-cyber-primary">
              Username
            </label>
            <input
              id="usernameReg"
              maxLength={USER_FIELD_MAX_LENGTH.username}
              name="username"
              type="text"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              required
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              className="mt-1 block w-full px-3 py-2 bg-cyber-bg border border-cyber-secondary rounded-md shadow-sm placeholder-cyber-muted focus:outline-none focus:ring-2 focus:ring-cyber-secondary focus:border-cyber-secondary"
            />
          </div>
          <div>
            <label htmlFor="emailReg" className="block text-sm font-medium text-cyber-primary">
              Email
            </label>
            <input
              id="emailReg"
              maxLength={USER_FIELD_MAX_LENGTH.email}
              name="email"
              type="email"
              required
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              className="mt-1 block w-full px-3 py-2 bg-cyber-bg border border-cyber-secondary rounded-md shadow-sm placeholder-cyber-muted focus:outline-none focus:ring-2 focus:ring-cyber-secondary focus:border-cyber-secondary"
            />
          </div>
          <div>
            <label htmlFor="passwordReg" className="block text-sm font-medium text-cyber-primary">
              Password
            </label>
            <input
              id="passwordReg"
              maxLength={USER_FIELD_MAX_LENGTH.password}
              name="password"
              type="password"
              required
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              className="mt-1 block w-full px-3 py-2 bg-cyber-bg border border-cyber-secondary rounded-md shadow-sm placeholder-cyber-muted focus:outline-none focus:ring-2 focus:ring-cyber-secondary focus:border-cyber-secondary"
            />
          </div>
          <div>
            <label htmlFor="phoneReg" className="block text-sm font-medium text-cyber-primary">
              Phone (Optional)
            </label>
            <input
              id="phoneReg"
              maxLength={USER_FIELD_MAX_LENGTH.phone}
              name="phone"
              type="tel"
              value={phone}
              onChange={(e) => setPhone(e.target.value)}
              className="mt-1 block w-full px-3 py-2 bg-cyber-bg border border-cyber-secondary rounded-md shadow-sm placeholder-cyber-muted focus:outline-none focus:ring-2 focus:ring-cyber-secondary focus:border-cyber-secondary"
            />
          </div>
          {error && <p className="text-sm text-cyber-red text-center">{error}</p>}
          <button
            type="submit"
            disabled={isLoading}
            className="w-full flex justify-center py-2 px-4 border border-transparent rounded-md shadow-sm text-sm font-medium text-cyber-bg-darker bg-cyber-secondary hover:bg-cyber-hover-secondary focus:outline-none focus:ring-2 focus:ring-offset-2 focus:ring-offset-cyber-bg focus:ring-cyber-secondary disabled:opacity-50 transition-colors duration-300"
          >
            {isLoading ? 'Registering...' : 'Register'}
          </button>
        </form>
        <p className="mt-4 text-center text-sm text-cyber-muted">
          Already have an account?{' '}
          <button onClick={() => navigate('/login')} className="font-medium text-cyber-primary hover:text-cyber-hover-primary underline">
            Login here
          </button>
        </p>
      </div>
    </div>
  );
};

export default RegisterForm; 