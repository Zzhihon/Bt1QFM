// 主题的唯一定义：类名与 CSS 变量都从这里来（index.css 只留 :root 上的默认值，与极简主义相同）。
// 原来 main.tsx 与 SettingsView 各有一份初始化，index.css 另有三段主题变量：
// .theme-cyber 与这里的 theme-cyberpunk 对不上从未生效，其余被这里设的行内变量盖住，只剩 --cyber-red 起作用

export interface Theme {
  name: string;
  className: string;
  colors: {
    'cyber-bg': string;
    'cyber-bg-darker': string;
    'cyber-text': string;
    'cyber-primary': string;
    'cyber-secondary': string;
    'cyber-hover-primary': string;
    'cyber-hover-secondary': string;
    'cyber-red': string;
  };
}

export const themes: Theme[] = [
  {
    name: '赛博朋克',
    className: 'theme-cyberpunk',
    colors: {
      'cyber-bg': '#0A0F37',
      'cyber-bg-darker': '#05081E',
      'cyber-text': '#F0F0F0',
      'cyber-primary': '#FF00D6',
      'cyber-secondary': '#372963',
      'cyber-hover-primary': '#E000E0',
      'cyber-hover-secondary': '#00E0E0',
      'cyber-red': '#EF4444',
    }
  },
  {
    name: '极简主义',
    className: 'theme-minimal',
    colors: {
      'cyber-bg': '#FFFFFF',
      'cyber-bg-darker': '#F5F5F5',
      'cyber-text': '#333333',
      'cyber-primary': '#2563EB',
      'cyber-secondary': '#64748B',
      'cyber-hover-primary': '#1D4ED8',
      'cyber-hover-secondary': '#475569',
      'cyber-red': '#EF4444',
    }
  },
  {
    name: '暗夜模式',
    className: 'theme-dark',
    colors: {
      'cyber-bg': '#1A1A1A',
      'cyber-bg-darker': '#000000',
      'cyber-text': '#E5E5E5',
      'cyber-primary': '#10B981',
      'cyber-secondary': '#4B5563',
      'cyber-hover-primary': '#059669',
      'cyber-hover-secondary': '#374151',
      'cyber-red': '#F85149',
    }
  },
  {
    name: '复古风格',
    className: 'theme-retro',
    colors: {
      'cyber-bg': '#2C1810',
      'cyber-bg-darker': '#1A0F0A',
      'cyber-text': '#F5E6D3',
      'cyber-primary': '#D4AF37',
      'cyber-secondary': '#8B4513',
      'cyber-hover-primary': '#B8860B',
      'cyber-hover-secondary': '#654321',
      'cyber-red': '#DC143C',
    }
  }
];

const STORAGE_KEY = 'selectedTheme';
const defaultTheme = themes.find((t) => t.className === 'theme-minimal')!;

/** 本地保存的主题。存的是整个主题对象（旧版也这样存，旧版页面读它时要用到 colors），这里只认 className，颜色以上面的定义为准 */
export function storedTheme(): Theme {
  try {
    const saved = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? 'null') as { className?: unknown } | null;
    return themes.find((t) => t.className === saved?.className) ?? defaultTheme;
  } catch {
    return defaultTheme;
  }
}

/** '#0A0F37' → '10 15 55'：CSS 变量存 RGB 分量，Tailwind 按 rgb(var(--x) / 透明度) 取色（见 tailwind.config.js） */
const rgbChannels = (hex: string): string => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16)).join(' ');

/** 把主题用到页面上：换上它的类名，写上它的 CSS 变量（RGB 分量） */
export function applyTheme(theme: Theme): void {
  const root = document.documentElement;
  themes.forEach((t) => root.classList.remove(t.className));
  root.classList.add(theme.className);
  Object.entries(theme.colors).forEach(([key, value]) => root.style.setProperty(`--${key}`, rgbChannels(value)));
}

/** 选定主题：用到页面上并保存 */
export function selectTheme(theme: Theme): void {
  applyTheme(theme);
  localStorage.setItem(STORAGE_KEY, JSON.stringify(theme));
}
