import '@hanzo/design/tokens/fonts.css';
import '@hanzo/design/tokens/colors.css';
import '@hanzo/design/tokens/typography.css';
import '@hanzo/design/tokens/spacing.css';
import '@hanzo/design/tokens/radius.css';
import '@hanzo/design/tokens/elevation.css';
import '@hanzo/design/tokens/motion.css';
import '@hanzo/design/tokens/z.css';
import '@hanzo/design/tokens/base.css';
import '@hanzo/font/css';
import '@xyflow/react/dist/style.css';
import './app.css';

import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';

import { App } from './app.tsx';

const root = document.getElementById('root');
if (!root) throw new Error('root element missing');

createRoot(root).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
