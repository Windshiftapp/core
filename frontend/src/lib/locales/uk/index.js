/**
 * Ukrainian (uk) translations - Aggregated module
 * Lazy-loaded locale; missing keys fall back to English
 */

import { createLocale } from '../createLocale.js';
import actions from './actions.js';
import admin from './admin.js';
import analytics from './analytics.js';
import auth from './auth.js';
import channels from './channels.js';
import common from './common.js';
import email from './email.js';
import misc from './misc.js';
import navigation from './navigation.js';
import teams from './teams.js';
import testing from './testing.js';
import time from './time.js';
import ui from './ui.js';
import workflows from './workflows.js';
import workspace from './workspace.js';
import pages from './pages.js';
import adminOperations from './adminOperations.js';
import agents from './agents.js';
import dashboard from './dashboard.js';
import zammad from './zammad.js';
import mobile from './mobile.js';
import tooltips from './tooltips.js';

export default createLocale({
  common,
  email,
  auth,
  workspace,
  admin,
  testing,
  time,
  channels,
  workflows,
  ui,
  navigation,
  misc,
  actions,
  analytics,
  teams,
  pages,
  adminOperations,
  agents,
  dashboard,
  zammad,
  mobile,
  tooltips,
});
