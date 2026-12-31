// Code runs as a module, and much of what's written for Node still says require().
import { createRequire } from 'node:module';

globalThis.require = createRequire('/work/');
