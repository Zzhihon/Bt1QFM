// 主题色是 CSS 变量里的十六进制（src/utils/theme.ts 按主题写入）。按 Tailwind 3 的写法 var(--x) 不能加透明度，
// bg-cyber-bg/50 这类类名不生成样式；用 color-mix 混入透明，<alpha-value> 由 Tailwind 换成透明度
const cyber = (name) => `color-mix(in srgb, var(--${name}) calc(<alpha-value> * 100%), transparent)`;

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