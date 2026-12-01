import { fetchAPI } from './core.js';
import { createCrudClient } from './createCrudClient.js';
import { buildQueryString } from './utils.js';

export const notifications = {
  getAll: (params = {}) => {
    return fetchAPI(`/notifications${buildQueryString(params)}`);
  },
  create: (data) =>
    fetchAPI('/notifications', {
      method: 'POST',
      body: JSON.stringify(data),
    }),
  clearAll: () =>
    fetchAPI('/notifications', {
      method: 'DELETE',
    }),
  dismiss: (id) =>
    fetchAPI(`/notifications/${id}`, {
      method: 'DELETE',
    }),
  markAsRead: (id) =>
    fetchAPI(`/notifications/${id}/read`, {
      method: 'PATCH',
    }),
  markAllAsRead: () =>
    fetchAPI('/notifications/read-all', {
      method: 'PATCH',
    }),
  markAllAsSeen: () =>
    fetchAPI('/notifications/seen-all', {
      method: 'PATCH',
    }),

  markItemAsRead: (itemId) =>
    fetchAPI('/notifications/mark-item-read', {
      method: 'POST',
      body: JSON.stringify({ item_id: itemId }),
    }),
};

export const notificationSettings = {
  ...createCrudClient('/notification-settings'),
  getAvailableEvents: () => fetchAPI('/notification-settings/available-events'),
};

export const configurationSetNotifications = {
  getForConfigurationSet: (configSetId) =>
    fetchAPI(`/configuration-sets/${configSetId}/notification-settings`),

  assign: (configSetId, data) =>
    fetchAPI(`/configuration-sets/${configSetId}/notification-settings`, {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  unassign: (configSetId, assignmentId) =>
    fetchAPI(`/configuration-sets/${configSetId}/notification-settings/${assignmentId}`, {
      method: 'DELETE',
    }),

  getAvailable: (configSetId) =>
    fetchAPI(`/configuration-sets/${configSetId}/available-notification-settings`),
};
