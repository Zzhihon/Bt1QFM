// 主题色是 CSS 变量里的 RGB 分量（src/utils/theme.ts 按主题写入，如 --cyber-bg: 10 15 55），
// <alpha-value> 由 Tailwind 换成透明度，bg-cyber-bg/50 这类带透明度的类才生成样式。
// 不用 color-mix：Vite 默认的构建目标（Safari 14、Chrome 87）不支持它，整条颜色声明会被丢掉（批次 111）
const cyber = (name) => `rgb(var(--${name}) / <alpha-value>)`;

/** @type {import('tailwindcss').Config} */
export default {
  content: [
    "./index.html",
    "./src/**/*.{js,ts,jsx,tsx}",
  ],
  theme: {
    extend: {
      colors: {
        'cyber-bg': cyber('cyber-bg'),
        'cyber-bg-darker': cyber('cyber-bg-darker'),
        'cyber-text': cyber('cyber-text'),
        'cyber-primary': cyber('cyber-primary'),
        'cyber-secondary': cyber('cyber-secondary'),
        'cyber-hover-primary': cyber('cyber-hover-primary'),
        'cyber-hover-secondary': cyber('cyber-hover-secondary'),
        'cyber-accent': cyber('cyber-primary'),
        'cyber-muted': cyber('cyber-secondary'), // 次要文字、不可用状态；原来没有定义，二十多处 text-cyber-muted 不生成样式
        'cyber-red': cyber('cyber-red'),
      }
    },
  },
  plugins: [],
} 