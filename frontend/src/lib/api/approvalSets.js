import { fetchV2Data } from './core.js';
import { createCrudClient } from './createCrudClient.js';

export const approvalSets = {
  ...createCrudClient('/approval-sets', { v2: true, allV2: true }),
  getByWorkflow: (workflowId) => fetchV2Data(`/workflows/${workflowId}/approval-sets`),
};
