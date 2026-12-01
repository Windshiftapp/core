<script>
  import FormField from '../components/FormField.svelte';
  import { onDestroy } from 'svelte';
  import { links } from '../api/configuration.js';
  import { BasePicker } from '../pickers';
  import Label from '../components/Label.svelte';
  import StatusPill from '../components/StatusPill.svelte';
  import ModalHeader from './ModalHeader.svelte';
  import { createDurationSync, durationToString, parseWholeMinutes } from '../utils/timeUtils.js';
  import Modal from './Modal.svelte';
  import DialogFooter from './DialogFooter.svelte';
  import { t } from '../stores/i18n.svelte.js';
  import { customerDisplayName } from '../utils/customerLabel.js';
  import { getUserTimezone, worklogDateKey } from '../utils/dateFormatter.js';
  import { authStore } from '../stores/auth.svelte.js';
  import {
    dateKeyInZone,
    formatClockInZone,
    instantForCivilClock,
    minutesBetweenCivilClocks
  } from '../utils/worklogTimezone.js';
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

  const durationSync = createDurationSync(); // Guarded updates to avoid recursive time sync
  // Clock the current duration string placed ('start' or 'end'), or null when
  // the user supplied the clocks themselves.
  let durationAnchor = null;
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

  // The field being edited wins; the other two are filled from it. Without
  // this, a clock entered before its partner leaves the duration blank, and the
  // entry cannot be saved (GH #624). `durationAnchor` records the clock a typed
  // duration placed, so a compound duration keeps moving that clock instead of
  // the one the user entered.
  //
  // Clock arithmetic runs through the selected date in the form timezone, not
  // on the wall clock alone: on a DST day the elapsed span of 00:00-04:00 is
  // three hours, and a typed duration has to place its partner accordingly or
  // the saved interval disagrees with the displayed clocks.
  const MAX_DURATION_MINUTES = 24 * 60;

  // Null when the string cannot become stored minutes; the value is never used
  // to move a clock or enable a save in that case.
  function parsedDurationMinutes() {
    return parseWholeMinutes(formData.duration);
  }

  function shiftClock(clock, minutes) {
    const instant = instantForCivilClock(formData.date, clock, formTimezone);
    if (instant == null) return null;
    return formatClockInZone(instant + minutes * 60, formTimezone);
  }

  function deriveDurationFromClocks() {
    if (!formData.start_time || !formData.end_time) return;
    const minutes = minutesBetweenCivilClocks(
      formData.date,
      formData.start_time,
      formData.end_time,
      formTimezone
    );
    if (minutes > 0) {
      formData.duration = durationToString(minutes);
      durationAnchor = null;
    }
  }

  function placeEndFromDuration() {
    const minutes = parsedDurationMinutes();
    if (!formData.start_time || minutes == null || minutes <= 0) return false;
    const end = shiftClock(formData.start_time, minutes);
    if (!end) return false;
    formData.end_time = end;
    durationAnchor = 'end';
    return true;
  }

  function placeStartFromDuration() {
    const minutes = parsedDurationMinutes();
    if (!formData.end_time || minutes == null || minutes <= 0) return false;
    const start = shiftClock(formData.end_time, -minutes);
    if (!start) return false;
    formData.start_time = start;
    durationAnchor = 'start';
    return true;
  }

  // Handle start time changes
  function onStartTimeChange() {
    durationSync.guard(() => {
      durationAnchor = null;
      if (!formData.start_time) return;
      // A typed duration survives an invalid edit; the clocks fill a blank one.
      if (formData.duration) {
        placeEndFromDuration();
      } else {
        deriveDurationFromClocks();
      }
    });
  }

  // Handle duration changes
  function onDurationChange() {
    durationSync.guard(() => {
      const minutes = parsedDurationMinutes();
      // An unusable duration leaves the clocks alone instead of being dropped.
      if (minutes == null || minutes <= 0 || minutes > MAX_DURATION_MINUTES) return;
      if (durationAnchor === 'start') {
        placeStartFromDuration();
      } else if (durationAnchor === 'end') {
        placeEndFromDuration();
      } else if (!placeEndFromDuration()) {
        // Only an end clock so far: it stays put and the start follows.
        placeStartFromDuration();
      }
    });
  }

  // Handle end time changes
  function onEndTimeChange() {
    durationSync.guard(() => {
      durationAnchor = null;
      if (!formData.end_time) return;
      if (formData.start_time) {
        deriveDurationFromClocks();
      } else {
        placeStartFromDuration();
      }
    });
  }

  function getProjectName(projectId) {
    const project = projects.find(p => p.id === projectId);
    return project ? project.name : 'Unknown Project';
  }

  function getWorkItemTitle(itemId) {
    const workItem = workItems.find(w => w.id === itemId);
    return workItem ? workItem.title : 'Unknown Work Item';
  }

  function handleSave() {
    // Complete the pair the form implies before building the payload. An empty
    // partner follows a usable duration; a cleared duration follows two
    // distinct clocks so the displayed span stays honest. An unusable duration
    // is never replaced here: the form stays invalid instead.
    const minutes = parsedDurationMinutes();
    if (minutes != null && minutes > 0 && minutes <= MAX_DURATION_MINUTES) {
      if (formData.start_time && !formData.end_time) placeEndFromDuration();
      else if (!formData.start_time && formData.end_time) placeStartFromDuration();
    } else if (!formData.duration) {
      deriveDurationFromClocks();
    }
    const timeChanged =
      formData.date !== initialTimeFields.date ||
      formData.start_time !== initialTimeFields.start_time ||
      formData.end_time !== initialTimeFields.end_time ||
      formData.duration !== initialTimeFields.duration;
    // A create, or an edit that touched any time field, submits the full
    // civil date/clocks/duration in the explicit form timezone. A metadata-only
    // edit sends no time fields so the stored interval is preserved exactly.
    // The displayed clock pair is the interval: the server derives the elapsed
    // duration from it, and submitting a client-computed duration alongside
    // would be cross-checked against those clocks and rejected when they differ
    // (a PATCH also fills an omitted clock from the stored entry). Only an
    // entry with no clocks at all is submitted as a duration alone.
    const clocksSet = !!formData.start_time && !!formData.end_time;
    const timeFields = (!editingWorklog || timeChanged)
      ? {
          date: formData.date,
          timezone: formTimezone,
          ...(formData.start_time ? { start_time: formData.start_time } : {}),
          ...(clocksSet ? { end_time: formData.end_time } : {}),
          ...(!clocksSet && formData.duration ? { duration: formData.duration } : {})
        }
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

  const hasDistinctClocks = $derived(
    !!formData.start_time && !!formData.end_time && formData.start_time !== formData.end_time
  );
  // An empty duration is fine when the clocks define the interval; a nonempty
  // one has to parse and stay within one worklog's limit (the server caps at
  // 24 hours, and a longer span would wrap into a shorter clock pair if it were
  // placed).
  const durationIsValid = $derived(
    !formData.duration ||
      (parsedDurationMinutes() != null &&
        parsedDurationMinutes() > 0 &&
        parsedDurationMinutes() <= MAX_DURATION_MINUTES)
  );
  const durationError = $derived(
    durationTouched && !durationIsValid ? t('time.invalidDuration') : ''
  );
  const isFormValid = $derived(
    formData.project_id &&
      formData.description.trim() &&
      durationIsValid &&
      (formData.duration || hasDistinctClocks)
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
          size="small"
          bind:value={formData.date}
        />
      </div>
    </div>

    <!-- Helper text -->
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
