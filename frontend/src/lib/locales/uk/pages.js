/**
 * Ukrainian (uk) - Knowledge pages (wiki) translations
 *
 * Surfaces:
 *   - PagesView (left tree + editor pane)
 *   - PageMoveDialog
 *   - PagePermissionsDialog
 */
export default {
  pages: {
    // Sidebar / drilldown nav
    backWorkspace: 'Робочий простір',
    treeHeading: 'Сторінки',
    addPageAria: 'Додати сторінку',
    untitled: 'Без назви',
    treeLoading: 'Завантаження…',
    treeEmptyTitle: 'Сторінок ще немає',
    treeEmptyDescription: 'Натисніть кнопку + вгорі, щоб створити першу сторінку.',

    // Per-item kebab menu
    menuAddChild: 'Додати дочірню сторінку',
    menuRename: 'Перейменувати',
    menuMove: 'Перемістити',
    menuPermissions: 'Дозволи',
    menuHistory: 'Історія',
    menuPrint: 'Друкувати',
    menuArchive: 'Архівувати',

    // Chrome-free print / save-to-PDF view (opened in a new tab)
    print: {
      button: 'Друкувати',
      back: 'Назад до сторінки',
      loading: 'Підготовка сторінки до друку…',
      error: 'Не вдалося завантажити сторінку.',
    },

    // Revision history drawer
    history: {
      title: 'Історія ревізій',
      empty: 'Ревізій ще немає.',
      loadError: 'Не вдалося завантажити історію ревізій.',
      restoreTitle: 'Відновити ревізію #{rev}?',
      restoreMessage:
        'Поточний вміст сторінки буде замінено вмістом вибраної ревізії, а відновлення буде зафіксовано як нову ревізію.',
      restoreConfirm: 'Відновити',
      restoreAction: 'Відновити #{rev}',
      restoring: 'Відновлення…',
      restoredOK: 'Ревізію #{rev} відновлено.',
      restoreError: 'Не вдалося відновити ревізію.',
    },

    // Page pane
    pageLoading: 'Завантаження сторінки…',
    titlePlaceholder: 'Без назви',
    editorPlaceholder: 'Почніть писати…',
    tocHeading: 'На цій сторінці',
    tocAriaLabel: 'Зміст',

    overviewHeading: 'Нещодавно оновлені',
    overviewDescription: 'Поверніться до сторінок, над якими ви працювали.',
    overviewUpdated: 'Оновлено {time}',
    overviewError: 'Не вдалося завантажити сторінки',
    overviewEmptyTitle: 'Сторінок ще немає',
    overviewEmptyDescription: 'Створіть першу сторінку кнопкою + на бічній панелі.',

    // Action buttons on the open page
    save: 'Зберегти',
    move: 'Перемістити',
    permissions: 'Дозволи',
    archive: 'Архівувати',

    // Auto-save status indicator next to the toolbar kebab
    statusSaving: 'Збереження…',
    statusSaved: 'Збережено',
    statusUnsaved: 'Не збережено',
    statusError: 'Помилка збереження',

    // Public knowledge-base publication banner (green bar above the page)
    publiclyViewableBanner:
      'Публічно доступна — цю сторінку опубліковано через базу знань порталу, і її можуть читати користувачі порталу.',
    publiclyViewableBannerWithPortals:
      'Публічно доступна — цю сторінку опубліковано через базу знань {portals}, і її можуть читати користувачі порталу.',

    // Segmented Edit / Read mode toggle
    modeEdit: 'Редагування',
    modeRead: 'Читання',
    modeAria: 'Режим перегляду',
    canvasWide: 'Використовувати полотно на всю ширину',
    canvasComfortable: 'Використовувати полотно зручної для читання ширини',

    // Error fallbacks
    errorLoadTree: 'Не вдалося завантажити сторінки',
    errorLoadPage: 'Не вдалося завантажити сторінку',
    errorSave: 'Не вдалося зберегти',
    errorCreate: 'Не вдалося створити сторінку',
    errorArchive: 'Не вдалося архівувати',

    // Discard / archive confirms
    discardTitle: 'Відкинути незбережені зміни?',
    discardMessage:
      'На поточній сторінці є незбережені зміни. Якщо ви перейдете на іншу, їх буде втрачено.',
    discardConfirm: 'Відкинути',
    discardCancel: 'Продовжити редагування',
    archiveTitle: 'Архівувати «{title}»?',
    archiveMessage:
      'Сторінку та всі її дочірні сторінки буде архівовано. Цю дію неможливо скасувати.',
    archiveConfirm: 'Архівувати',

    // Archived pages list (admin-only full-page view opened from the sidebar header)
    archivedOpenAria: 'Переглянути архівовані сторінки',
    archivedHeading: 'Архівовані сторінки',
    archivedSubtitle: 'Переглядайте та відновлюйте раніше архівовані сторінки.',
    archivedBack: 'Назад до сторінок',
    archivedEmpty: 'Архівованих сторінок немає',
    archivedColTitle: 'Назва',
    archivedColArchivedAt: 'Архівовано',
    archivedColArchivedBy: 'Ким архівовано',
    archivedUnarchive: 'Розархівувати',
    archivedUnarchiveTitle: 'Розархівувати «{title}»?',
    archivedUnarchiveMessage:
      'Сторінка знову з’явиться в дереві. Якщо її батьківська сторінка досі в архіві, сторінка залишатиметься прихованою, доки ви не розархівуєте й батьківську.',
    archivedUnarchiveConfirm: 'Розархівувати',
    archivedUnarchiveOK: 'Сторінку «{title}» відновлено',
    archivedLoadError: 'Не вдалося завантажити архівовані сторінки',
    archivedUnarchiveError: 'Не вдалося розархівувати сторінку',

    // Move dialog
    moveTitle: 'Перемістити «{title}»',
    moveSubtitle:
      'Виберіть нову батьківську сторінку. Сторінки, вкладені в поточну, приховано, бо вони утворили б цикл.',
    moveWorkspaceLabel: 'Цільовий робочий простір',
    moveWorkspacePlaceholder: 'Виберіть робочий простір…',
    moveParentLabel: 'Батьківська сторінка',
    moveSearchPlaceholder: 'Шукати сторінки…',
    moveRoot: 'Корінь робочого простору',
    moveCrossWorkspaceSummary: 'Сторінок у цьому піддереві: {count}.',
    moveCrossWorkspacePolicy:
      'Мітки, наявні й у цільовому робочому просторі, зберігаються. Явні дозволи, зв’язки з робочими елементами та посилання з навичок агентів вилучаються.',
    moveButton: 'Перемістити',
    moveCancel: 'Скасувати',
    errorLoadWorkspaces: 'Не вдалося завантажити робочі простори',
    errorMove: 'Не вдалося перемістити',

    // Permissions dialog
    permsTitle: 'Дозволи сторінки',
    permsEffectiveAccess: 'Ваш фактичний доступ: {level}',
    permsEffectiveAccessNone: 'немає',
    permsLoading: 'Завантаження…',
    permsInheritLabel: 'Успадковувати дозволи від батьківських сторінок',
    permsInheritHint:
      'Якщо успадкування ввімкнено і явних дозволів немає, доступ визначають дозволи ролей робочого простору. Якщо вимкнути успадкування без явних дозволів, сторінка буде доступна лише адміністраторам.',
    permsExplicitGrants: 'Явні дозволи',
    permsEmptyGrantsTitle: 'Для цієї сторінки немає явних дозволів.',
    permsEmptyGrantsDescription: 'Успадкування та ролі робочого простору й надалі діють.',
    permsColumnPrincipal: 'Суб’єкт',
    permsColumnLevel: 'Рівень',
    permsRemove: 'Вилучити',
    permsRemoveTitle: 'Вилучити дозвіл?',
    permsRemoveMessage: 'Цей дозвіл буде вилучено зі сторінки. Пізніше його можна додати знову.',
    permsRemoveConfirm: 'Вилучити',
    permsRemoveCancel: 'Скасувати',
    permsClose: 'Закрити',
    permsAdd: 'Додати',
    permsPrincipalUser: 'Користувач',
    permsPrincipalGroup: 'Група',
    permsPrincipalRole: 'Роль',
    permsLevelView: 'Перегляд',
    permsLevelEdit: 'Редагування',
    permsLevelAdmin: 'Адміністрування',
    permsPickUser: 'Виберіть користувача',
    permsPickGroup: 'Виберіть групу',
    permsPickRole: 'Виберіть роль',
    permsErrorNoPrincipal: 'Виберіть суб’єкт, перш ніж додавати дозвіл',
    permsErrorLoad: 'Не вдалося завантажити дозволи',
    permsErrorInherit: 'Не вдалося оновити успадкування',
    permsErrorGrant: 'Не вдалося додати дозвіл',
    permsErrorRevoke: 'Не вдалося відкликати',

    // Page labels (workspace-scoped, attach to pages only)
    labelsTitle: 'Мітки',
    labelsAdd: 'Додати мітку',
    labelsCreate: 'Створити мітку',
    labelsCreateNamed: 'Створити «{name}»',
    labelsSearchPlaceholder: 'Шукати або створити…',
    labelsFilterTitle: 'Фільтрувати за міткою',
    labelsFilterPlaceholder: 'Фільтрувати сторінки за міткою',
    labelsFilterClear: 'Очистити фільтр',
    labelsEmpty: 'Міток ще немає',
    labelsNameRequired: 'Назва мітки обов’язкова',
    labelsDuplicate: 'Мітка з такою назвою вже існує',
    labelsDeleteConfirm: 'Видалити цю мітку? Її буде вилучено з усіх сторінок, до яких її додано.',
    labelsDelete: 'Видалити мітку',
    labelsRemoveAria: 'Вилучити мітку {name}',
    labelsErrorLoad: 'Не вдалося завантажити мітки',
    labelsErrorSave: 'Не вдалося зберегти мітку',
    labelsErrorAttach: 'Не вдалося додати мітку',
    labelsErrorDetach: 'Не вдалося вилучити мітку',

    // Sidebar title search
    searchAria: 'Шукати сторінки',
    searchPlaceholder: 'Шукати сторінки…',
    searchClear: 'Очистити пошук',

    // Sidebar tree expand/collapse
    toggleSubtreeAria: '{title}: показати або приховати дочірні сторінки',
    expandAllAria: 'Розгорнути все',
    collapseAllAria: 'Згорнути все',

    // Linked work items button + popover (top-right on page detail)
    workItemsButton: 'Робочі елементи',
    workItemsAria: 'Показати пов’язані робочі елементи',
    workItemsEmpty: 'Жоден робочий елемент ще не посилається сюди',
    workItemsLoading: 'Завантаження робочих елементів…',
    workItemsTitle: 'Робочі елементи',
    addWorkItem: 'Додати робочий елемент',
    addWorkItemCancel: 'Скасувати',
    addWorkItemSearchPlaceholder: 'Шукати робочі елементи…',
    removeWorkItemLink: 'Вилучити зв’язок з робочим елементом',
    workItemsErrorLoad: 'Не вдалося завантажити пов’язані робочі елементи',
    workItemsErrorLink: 'Не вдалося пов’язати робочий елемент',
    workItemsErrorUnlink: 'Не вдалося вилучити зв’язок з робочим елементом',
  },
};
