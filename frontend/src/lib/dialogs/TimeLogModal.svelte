<script>
  import FormField from '../components/FormField.svelte';
  import { onDestroy } from 'svelte';
  import { links } from '../api/configuration.js';
  import { BasePicker } from '../pickers';
  import Label from '../components/Label.svelte';
  import StatusPill from '../components/StatusPill.svelte';
  import ModalHeader from './ModalHeader.svelte';
  import Modal from './Modal.svelte';
  import DialogFooter from './DialogFooter.svelte';
  import { t } from '../stores/i18n.svelte.js';
  import { customerDisplayName } from '../utils/customerLabel.js';
  import { getUserTimezone, worklogDateKey } from '../utils/dateFormatter.js';
  import { authStore } from '../stores/auth.svelte.js';
  import { dateKeyInZone, formatClockInZone } from '../utils/worklogTimezone.js';
  import { resolveWorklogInterval } from '../utils/worklogInterval.js';
	import TextField from '../components/TextField.svelte';

  // Configuration props
  let {
    defaultProjectId = null,
    defaultItemId = null,
    defaultDate = null,
    defaultStartTime = null,
    showProjectField = true,
    showWorkItemField = true,
    allowProjectChange = true,
    projects = [],
    customers = [],
    workItems = [],
    workspaces = [],
    editingWorklog = null,
    draft = null,
    onsave = () => {},
    oncancel = () => {},
    ondiscard = null
  } = $props();

  // Interpret clocks in the profile timezone; stored business dates are
  // UTC-midnight keys, not instants to convert into that timezone.
  const formTimezone = $derived(getUserTimezone(authStore?.currentUser));

  // Helper to format minutes to duration string
  function formatDurationFromMinutes(minutes) {
    if (!minutes) return '';
    const hours = Math.floor(minutes / 60);
    const mins = minutes % 60;
    if (hours === 0) return `${mins}m`;
    if (mins === 0) return `${hours}h`;
    return `${hours}h ${mins}m`;
  }

  let durationTouched = $state(false);
  // Worklogs and drafts share the same field names (absolute unix timestamps
  // plus duration_minutes), so one source record drives the editable form.
  const sourceRecord = editingWorklog ?? draft ?? null;
  const isDraft = $derived(!!draft && !editingWorklog);
  // Snapshot props for the editable form; updates are then user-driven, not prop-driven.
  // svelte-ignore state_referenced_locally
  let formData = $state({
    project_id: sourceRecord?.project_id ?? defaultProjectId,
    item_id: sourceRecord?.item_id ?? defaultItemId,
    description: sourceRecord?.description ?? '',
    date: sourceRecord
      ? (sourceRecord.date != null
          ? worklogDateKey(sourceRecord.date)
          : dateKeyInZone(sourceRecord.start_time, formTimezone))
      : (defaultDate ?? dateKeyInZone(Date.now() / 1000, formTimezone)),
    start_time: sourceRecord?.start_time != null ? formatClockInZone(sourceRecord.start_time, formTimezone) : (defaultStartTime ?? ''),
    end_time: sourceRecord?.end_time != null ? formatClockInZone(sourceRecord.end_time, formTimezone) : '',
    duration: sourceRecord?.duration_minutes != null ? formatDurationFromMinutes(sourceRecord.duration_minutes) : ''
  });

  // Time fields the form was opened with; an edit that leaves them untouched
  // must not resubmit them, so the server preserves the stored interval exactly.
  const initialTimeFields = {
    date: formData.date,
    start_time: formData.start_time,
    end_time: formData.end_time,
    duration: formData.duration
  };

  // Initialize form data when defaults change
  $effect(() => {
    if (defaultProjectId && !formData.project_id) {
      formData.project_id = defaultProjectId;
    }
    if (defaultItemId && !formData.item_id) {
      formData.item_id = defaultItemId;
    }
  });

  // Prepare projects for combobox with customer info (only Active projects can have time logged)
  const projectOptions = $derived(projects
    .filter(project => project.status === 'Active')
    .map(project => {
      const customer = customers.find(c => c.id === project.customer_id);
      return {
        id: project.id,
        name: project.name,
        subtitle: customerDisplayName(
          project.customer_name ?? customer?.name,
          project.customer_builtin_key ?? customer?.builtin_key,
          t
        ) || 'Unknown Customer',
        project
      };
    }));

  let workItemResults = $state(null);
  let searchingWorkItems = $state(false);
  let selectedWorkItem = $state(null);
  let workItemSearchVersion = 0;

  function resetWorkItemSearch() {
    workItemSearchVersion += 1;
    workItemResults = null;
    searchingWorkItems = false;
  }

  onDestroy(() => { workItemSearchVersion += 1; });

  async function searchWorkItems(query) {
    const trimmedQuery = query.trim();
    if (!trimmedQuery) {
      resetWorkItemSearch();
      return;
    }
    const version = ++workItemSearchVersion;
    searchingWorkItems = true;
    workItemResults = [];
    try {
      const results = await links.search(trimmedQuery, 'item', 20);
      if (version !== workItemSearchVersion) return;
      workItemResults = Array.isArray(results) ? results : [];
    } catch (error) {
      if (version !== workItemSearchVersion) return;
      console.error('Work item search failed:', error);
      workItemResults = [];
    } finally {
      if (version === workItemSearchVersion) searchingWorkItems = false;
    }
  }

  // Keep a remotely selected item available after the search closes.
  const initialWorkItems = $derived(selectedWorkItem && !workItems.some(item => item.id === selectedWorkItem.id)
    ? [selectedWorkItem, ...workItems]
    : workItems);
  const workItemOptions = $derived((workItemResults ?? initialWorkItems).map(item => ({
    id: item.id,
    title: item.title,
    subtitle: item.workspace_name || 'Unknown Workspace',
    status: item.status,
    item
  })));

  // The form holds three values and the user supplies two of them; the third is
  // derived by the shared resolver, which also owns validation. `supplied` is
  // that pair, seeded from the record and changed only by edits, so refining a
  // value keeps its partner instead of re-deriving from whatever is on screen.
  const FIELD_VALUES = { start: 'start_time', end: 'end_time', duration: 'duration' };

  /** @returns {import('../utils/worklogInterval.js').WorklogValue[]} */
  function initialSupplied() {
    const { start_time: start, end_time: end, duration } = formData;
    if (start && end) return ['start', 'end'];
    if (start && duration) return ['start', 'duration'];
    if (end && duration) return ['end', 'duration'];
    if (duration) return ['duration'];
    return start ? ['start'] : end ? ['end'] : [];
  }

  function resolveInterval() {
    return resolveWorklogInterval({
      supplied,
      date: formData.date,
      timezone: formTimezone,
      start: formData.start_time,
      end: formData.end_time,
      duration: formData.duration
    });
  }

  let supplied = $state(initialSupplied());
  // Seeded without writing back, so opening an entry never rewrites its stored
  // clocks (a description-only edit must resubmit nothing).
  let resolution = $state(resolveInterval());

  // The edited value joins the pair; it keeps the other clock when both are
  // set, otherwise the remaining value. Clearing a derived value keeps the pair
  // (it is re-derived), while clearing a supplied one removes it.
  /**
   * @param {import('../utils/worklogInterval.js').WorklogValue} field
   * @returns {import('../utils/worklogInterval.js').WorklogValue[]}
   */
  function nextSupplied(field) {
    const value = String(formData[FIELD_VALUES[field]] ?? '').trim();
    if (supplied.includes(field)) {
      return value ? supplied : supplied.filter((name) => name !== field);
    }
    if (!value) return supplied;
    if (field === 'duration') {
      if (formData.start_time) return ['duration', 'start'];
      if (formData.end_time) return ['duration', 'end'];
      return ['duration'];
    }
    const other = field === 'start' ? 'end' : 'start';
    if (formData[FIELD_VALUES[other]]) return [field, other];
    if (formData.duration) return [field, 'duration'];
    return [field];
  }

  // Apply an edit (or a date change, with no field) and show the resolution: the
  // derived value is written and a clock the pair no longer owns is cleared, so
  // the form never displays an entry the payload would not save. The raw
  // duration text stays with the user while it is the value they supplied.
  function applyInterval(field = null) {
    if (field) supplied = nextSupplied(field);
    resolution = resolveInterval();
    formData.start_time = resolution.start;
    formData.end_time = resolution.end;
    if (!supplied.includes('duration')) formData.duration = resolution.duration;
  }

  function onStartTimeChange() {
    applyInterval('start');
  }

  function onDurationChange() {
    applyInterval('duration');
  }

  function onEndTimeChange() {
    applyInterval('end');
  }

  // The clocks resolve against the selected date, so moving the date re-derives
  // the dependent value instead of reinterpreting it silently.
  function onDateChange() {
    applyInterval();
  }

  function getProjectName(projectId) {
    const project = projects.find(p => p.id === projectId);
    return project ? project.name : 'Unknown Project';
  }

  function getWorkItemTitle(itemId) {
    const workItem = workItems.find(w => w.id === itemId);
    return workItem ? workItem.title : 'Unknown Work Item';
  }

  // Save serializes the resolved interval without touching the form: clocks win
  // when both are set, and a duration-only entry is sent as whole minutes
  // because the server's duration parser has no day unit.
  function serializeInterval({ start, end, minutes }) {
    if (start && end) return { start_time: start, end_time: end };
    return minutes == null ? {} : { duration_minutes: minutes };
  }

  function handleSave() {
    // A metadata-only edit sends no time fields so the stored interval is
    // preserved exactly; anything else submits the resolved one.
    const timeFields = editsInterval
      ? { date: formData.date, timezone: formTimezone, ...serializeInterval(resolution) }
      : {};
    const data = {
      project_id: parseInt(formData.project_id),
      // An explicit null clears an existing link under merge-PATCH; an omitted
      // key would preserve the stored link after the user cleared the picker.
      item_id: formData.item_id ? parseInt(formData.item_id) : null,
      description: formData.description,
      ...timeFields
    };
    onsave({ detail: data });
  }

  function handleCancel() {
    oncancel();
  }

  // A create, or an edit that touched a time field, writes a new interval and
  // has to validate it. A metadata-only edit resubmits no time fields, so the
  // stored instants stand and an interval the form cannot express (an ambiguous
  // stored clock, for example) must not block it.
  const timeChanged = $derived(
    formData.date !== initialTimeFields.date ||
      formData.start_time !== initialTimeFields.start_time ||
      formData.end_time !== initialTimeFields.end_time ||
      formData.duration !== initialTimeFields.duration
  );
  const editsInterval = $derived(!editingWorklog || timeChanged);

  const durationError = $derived(
    durationTouched && editsInterval && resolution.error === 'invalid-duration'
      ? t('time.invalidDuration')
      : ''
  );
  const intervalNotice = $derived(
    !editsInterval
      ? ''
      : resolution.error === 'unrepresentable' || resolution.error === 'out-of-range'
        ? t('time.splitDuration')
        : resolution.error === 'invalid-clock'
          ? t('time.invalidClock')
          : ''
  );
  const isFormValid = $derived(
    !!formData.project_id &&
      !!formData.description.trim() &&
      (!editsInterval || (resolution.error == null && resolution.minutes != null))
  );
</script>

<Modal
  isOpen={true}
  dataTestid="time-log-modal"
  onclose={handleCancel}
  maxWidth="max-w-2xl"
  onSubmit={handleSave}
  submitDisabled={!isFormValid}
>
  {#snippet children(submitHint)}
  <!-- Header -->
  <ModalHeader title={editingWorklog ? t('time.editTimeEntry') : (isDraft ? t('time.completeTimeEntry') : t('time.logTime'))} showCloseButton={false} />

  <!-- Form -->
  <div class="p-6 space-y-4">
    <!-- Project Selection (shown at top when from work item) -->
    {#if showProjectField}
      <div>
        <FormField class="contents" requiredMark={!defaultItemId}>
        <Label color="default" required={!defaultItemId} class="mb-2">{t('time.timeTrackingProject')}</Label>
        <BasePicker
          id="time-log-project"
          bind:value={formData.project_id}
          items={projectOptions}
          placeholder={t('placeholders.searchProjects')}
          disabled={!allowProjectChange}
          searchFields={['name', 'subtitle']}
          getValue={(project) => project?.id}
          getLabel={(project) => project?.name ?? ''}
          optionTestid={(option) => `time-log-project-option-${option.value}`}
        >
          {#snippet itemSnippet({ item: project })}
            <div class="flex flex-col min-w-0">
              <span class="font-medium">{project.name}</span>
              {#if project.subtitle}
                <span class="text-xs" style="color: var(--ds-text-subtle);">{project.subtitle}</span>
              {/if}
            </div>
          {/snippet}
        </BasePicker>
        </FormField>
      </div>
    {/if}

    <!-- Work Item Selection (optional on time page) -->
    {#if showWorkItemField}
      <div>
        <FormField class="contents">
        <Label color="default" class="mb-2">{t('time.workItemOptional')}</Label>
        <BasePicker
          id="time-log-work-item"
          bind:value={formData.item_id}
          items={workItemOptions}
          placeholder={t('placeholders.searchWorkItems')}
          allowClear={true}
          serverSearch={true}
          loading={searchingWorkItems}
          onSearchChange={searchWorkItems}
          onClose={resetWorkItemSearch}
          optionTestid={(option) => `time-log-work-item-option-${option.value}`}
          getValue={(item) => item?.id}
          getLabel={(item) => item?.title ?? ''}
          onSelect={(item) => {
            selectedWorkItem = item?.item ?? null;
            if (item && !formData.description.trim()) {
              formData.description = item.title;
            }
          }}
        >
          {#snippet itemSnippet({ item: workItem })}
            <div class="flex flex-col min-w-0">
              <span class="font-medium text-sm truncate">{workItem.title}</span>
              {#if workItem.subtitle}
                <span class="text-xs truncate" style="color: var(--ds-text-subtle);">{workItem.subtitle}</span>
              {/if}
              {#if workItem.status}
                <StatusPill name={workItem.status} />
              {/if}
            </div>
          {/snippet}
        </BasePicker>
        </FormField>
      </div>
    {/if}

    <!-- Description -->
    <div>
      <TextField
        label={t('common.description')}
        id="time-log-description"
        required
        labelColor="default"
        placeholder={t('time.whatDidYouWorkOn')}
        size="small"
        bind:value={formData.description}
      />
    </div>

    <!-- Time fields. 2-up on phones (4 narrow columns are unusable at ~390px),
         4-up on sm+ where the modal is wide enough. -->
    <div class="grid grid-cols-2 sm:grid-cols-4 gap-3">
      <!-- Start Time -->
      <div>
        <TextField
          label={t('time.start')}
          id="time-log-start-time"
          labelColor="default"
          type="time"
          oninput={onStartTimeChange}
          size="small"
          bind:value={formData.start_time}
        />
      </div>

      <!-- Duration -->
      <div>
        <TextField
          label={t('time.duration')}
          id="time-log-duration"
          required
          labelColor="default"
          error={durationError}
          oninput={onDurationChange}
          onblur={() => {
            durationTouched = true;
          }}
          placeholder="2h"
          size="small"
          bind:value={formData.duration}
        />
      </div>

      <!-- End Time -->
      <div>
        <TextField
          label={t('time.end')}
          id="time-log-end-time"
          labelColor="default"
          type="time"
          oninput={onEndTimeChange}
          size="small"
          bind:value={formData.end_time}
        />
      </div>

      <!-- Date -->
      <div>
        <TextField
          label={t('common.date')}
          id="time-log-date"
          dataTestid="time-log-date"
          labelColor="default"
          type="date"
          onchange={onDateChange}
          size="small"
          bind:value={formData.date}
        />
      </div>
    </div>

    <!-- Interval notice and helper text -->
    {#if intervalNotice}
      <div class="text-xs text-ds-text-danger" role="alert" data-testid="time-log-interval-error">
        {intervalNotice}
      </div>
    {/if}
    <div class="text-xs" style="color: var(--ds-text-subtle);">
      {t('time.durationHelperText')}
    </div>

  </div>

  <!-- Footer -->
  <DialogFooter
    onCancel={handleCancel}
    onConfirm={handleSave}
    confirmLabel={editingWorklog ? t('time.updateEntry') : (isDraft ? t('time.bookTimeEntry') : t('time.logTime'))}
    disabled={!isFormValid}
    showKeyboardHint={true}
    confirmKeyboardHint={submitHint}
  >
    {#snippet extra()}
      {#if isDraft && ondiscard}
        <button
          type="button"
          class="text-sm font-medium hover:underline text-ds-text-danger"
          data-testid="time-log-discard"
          onclick={ondiscard}
        >
          {t('common.discard')}
        </button>
      {/if}
    {/snippet}
  </DialogFooter>
  {/snippet}
</Modal>
