import { mount } from 'svelte';
import './app.css';
import App from './App.svelte';
import { theme } from './lib/theme.svelte';

// Before anything shows, so a light page doesn't flash dark.
theme.start();

export default mount(App, { target: document.getElementById('app')! });
