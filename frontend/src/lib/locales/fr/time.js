/**
 * Traduction en français (fr) - Suivi du temps
 * Comprend les sections : time, timeProject, timeProjectCategory
 */

export default {
  time: {
    title: 'Suivi du temps',
    subtitle: 'Suivre le temps passé sur les éléments de travail',
    logTime: 'Saisir du temps',
    editTimeEntry: 'Modifier la saisie de temps',
    updateEntry: 'Mettre à jour la saisie',
    'completeTimeEntry': 'Terminer la saisie de temps',
    'bookTimeEntry': 'Enregistrer le temps',
    'drafts': 'Brouillons',
    'draftsEmptyTitle': 'Aucun brouillon',
    'draftsEmptyHint': 'Les saisies de temps incomplètes que vous enregistrez apparaissent ici.',
    'draftSaved': 'Enregistré comme brouillon — à compléter plus tard depuis le menu Temps et projets.',
    'timeBooked': 'Temps enregistré.',
    'draftDiscarded': 'Brouillon supprimé.',
    'bookFailed': 'Impossible d’enregistrer la saisie de temps.',
    'discardFailed': 'Impossible de supprimer le brouillon.',
    'menu': {
      'startTimerHint': 'Utilise l’élément de travail ouvert si disponible',
      'logWork': 'Saisir du temps',
      'logWorkHint': 'Saisir le temps manuellement',
    },
    timeSpent: 'Temps passé',
    remaining: 'Restant',
    estimate: 'Estimation',
    originalEstimate: 'Estimation initiale',
    hours: 'heures',
    minutes: 'minutes',
    days: 'jours',
    weeks: 'semaines',
    startTimer: 'Démarrer le chronomètre',
    stopTimer: 'Arrêter le chronomètre',
    pauseTimer: 'Mettre en pause',
    resumeTimer: 'Reprendre',
    timeLogged: 'Temps enregistré avec succès',
    timeTrackingProject: 'Projet de suivi du temps',
    noCustomer: 'Aucun client',
    workItemOptional: 'Élément de travail (optionnel)',
    whatDidYouWorkOn: 'Sur quoi avez-vous travaillé ?',
    start: 'Début',
    end: 'Fin',
    duration: 'Durée',
    durationHelperText:
      'Saisissez l’heure de début + la durée (2h) pour calculer automatiquement l’heure de fin, ou saisissez les heures de début + de fin pour calculer la durée. Formats de temps : 1h, 30m, 1h30m, 2h15m, 1d (=8h)',
    invalidDuration:
      'Saisissez une durée entre 1m et 24h, par exemple 2h ou 1h30m.',
    invalidClock:
      'Cette heure n’existe pas ou est ambiguë à cette date. Choisissez une autre heure.',
    splitDuration:
      'Le début et la fin ne peuvent pas représenter cette durée à cette date. Scindez l’entrée ou ajustez la durée.',

    // Feuille de temps
    timesheet: {
      title: 'Feuille de temps',
      subtitle: 'Aperçu hebdomadaire de la feuille de temps',
      total: 'Total',
      noEntries: 'Aucune saisie de temps cette semaine. Ajoutez un projet pour commencer.',
      projectItem: 'Projet / Élément de travail',
      addProject: 'Ajouter un projet à la feuille de temps…',
      removeProject: 'Retirer de la feuille de temps',
      showWeekends: 'Fins de semaine',
    },

    // Intégration / Configuration
    onboarding: {
      title: 'Configurer le suivi du temps',
      subtitle: 'Créons votre première organisation cliente et votre premier projet pour commencer',
      setupProgress: 'Progression de la configuration',
      stepOf: 'Étape {current} sur {total}',
      createCustomerTitle: 'Créer votre première organisation cliente',
      createCustomerDescription:
        'Une organisation cliente représente l’entreprise ou l’entité pour laquelle vous travaillez. Il peut s’agir d’un client, de votre employeur ou de votre propre entreprise.',
      createProjectTitle: 'Créer votre premier projet',
      createProjectDescription:
        'Les projets permettent d’organiser votre travail au sein d’un client. Vous pouvez suivre le temps consacré à des projets spécifiques.',
      organizationNameRequired: 'Le nom de l’organisation est obligatoire',
      projectNameRequired: 'Le nom du projet est obligatoire',
      failedToCreateCustomer: 'Échec de la création de l’organisation cliente. Veuillez réessayer.',
      failedToCreateProject: 'Échec de la création du projet. Veuillez réessayer.',
      customerCreatedSuccess: 'Organisation cliente « {name} » créée avec succès !',
      organizationNamePlaceholder: 'ex. Acme Corporation, TechStart Inc, Travail indépendant',
      emailPlaceholder: 'facturation@client.com',
      contactPersonPlaceholder: 'Jean Dupont',
      projectNamePlaceholder: 'ex. Développement Web, Conseil, Travaux généraux',
      projectDescriptionPlaceholder: 'Brève description du projet…',
      hourlyRateHint: 'Vous pourrez le définir plus tard si vous n’êtes pas sûr',
      skipForNow: 'Ignorer pour l’instant',
      completeSetup: 'Terminer la configuration',
    },

    // Catégories
    categories: {
      title: 'Catégories de projets',
      subtitle: 'Organiser les projets par catégories pour une meilleure gestion',
      newCategory: 'Nouvelle catégorie',
      noCategories: 'Aucune catégorie pour le moment',
      createFirstHint: 'Créez votre première catégorie pour organiser vos projets',
      failedToSave: 'Échec de l’enregistrement de la catégorie',
      failedToDelete: 'Échec de la suppression de la catégorie',
      confirmDelete: 'Voulez-vous vraiment supprimer « {name} » ?',
    },

    // Rapports
    reports: {
      title: 'Rapports',
      subtitle: 'Analyser vos données de suivi du temps et exporter des rapports',
      exportCSV: 'Exporter en CSV',
      exportPDF: 'Exporter en PDF',
      filters: 'Filtres',
      customer: 'Client',
      allCustomers: 'Tous les clients',
      allProjects: 'Tous les projets',
      descriptionFilter: 'Filtre de description',
      searchDescriptions: 'Rechercher dans les descriptions…',
      fromDate: 'Date de début',
      toDate: 'Date de fin',
      applyFilters: 'Appliquer les filtres',
      totalHours: 'Total des heures',
      totalEntries: 'Total des saisies',
      averagePerDay: 'Moyenne par jour',
      topProject: 'Projet principal',
      loadingReports: 'Chargement des rapports…',
      noEntriesFound: 'Aucune saisie de temps trouvée pour les filtres sélectionnés.',
      totalTime: 'Temps total',
      entriesShown: '{count} saisies affichées',
      // Rapports de projet
      projectReports: 'Rapports de projet',
      personal: 'Personnel',
      project: 'Projet',
      selectProject: 'Sélectionner un projet',
      budget: 'Budget',
      budgetUsage: 'Utilisation du budget',
      contributors: 'Contributeurs',
      memberBreakdown: 'Répartition par équipe',
      member: 'Membre',
      hoursLogged: 'Heures enregistrées',
      entries: 'Saisies',
      avgPerDay: 'Moy./jour',
      dailyHours: 'Heures quotidiennes',
      noBudgetSet: 'Aucun budget défini',
      noProjectSelected: 'Sélectionnez un projet pour afficher son rapport',
      printLoading: 'Préparation du rapport de temps pour l’impression…',
      printUnavailable:
        'Ce rapport de temps n’est plus disponible. Retournez aux rapports et exportez-le à nouveau.',
      backToReports: 'Retour aux rapports',
    },

    // Chronomètre
    timer: {
      goToWorkItem: 'Aller à l’élément de travail : {title}',
      expandTimer: 'Agrandir le chronomètre',
      collapseTimer: 'Réduire le chronomètre',
      project: 'Projet',
      workspace: 'Espace de travail',
    },

    // Projets
    projects: {
      title: 'Projets',
      subtitle: 'Gérer les projets globaux pour le suivi du temps dans les espaces de travail',
      addProject: 'Ajouter un projet',
      projectsTab: 'Projets',
      categoriesTab: 'Catégories',
      searchProjects: 'Rechercher des projets…',
      allCategories: 'Toutes les catégories',
      allStatuses: 'Tous les statuts',
      statusCount: '{count} statuts',
      noProjects:
        'Aucun projet trouvé. Créez votre premier projet pour commencer à suivre votre temps.',
      noProjectsInCategory: 'Aucun projet dans cette catégorie.',
      failedToSave: 'Échec de l’enregistrement du projet',
      deleteProject: 'Supprimer le projet',
      confirmDelete: 'Voulez-vous vraiment supprimer « {name} » ?',
      unknownCustomer: 'Client inconnu',
      project: 'Projet',
      customer: 'Client',
      rate: 'Taux',
      projectName: 'Nom du projet',
      descriptionOptional: 'Description (facultative)',
      hourlyRateOptional: 'Taux horaire (optionnel)',
    },

    // Calendrier
    calendar: {
      title: 'Calendrier hebdomadaire',
      itemCount: '{count} éléments',
      exportWeekToICS: 'Exporter la semaine en ICS',
      myWorkItems: 'Mes éléments de travail',
      dragToSchedule: 'Faites glisser les éléments pour les planifier',
      noWorkItems: 'Aucun élément de travail assigné',
      workItemsWillAppear:
        'Les éléments de travail apparaîtront ici lorsqu’ils vous seront assignés',
      itemsCompleted: '{completed} sur {total} éléments terminés',
      previousWeek: 'Semaine précédente',
      thisWeek: 'cette semaine',
      nextWeek: 'Semaine suivante',
      newTaskPlaceholder: 'Titre de la nouvelle tâche…',
      failedToCreateTask: 'Échec de la création de la tâche',
    },

    // Saisie de temps
    entry: {
      title: 'Saisie de temps',
      subtitle: 'Enregistrer vos heures de travail et gérer les saisies de temps',
      addTimeEntry: 'Ajouter une nouvelle saisie de temps',
      'needWorkspace': 'Ouvrez un espace de travail ou un élément de travail avant de démarrer un minuteur.',
      failedToSave:
        'Échec de l’enregistrement de la saisie de temps. Veuillez vérifier votre saisie.',
      confirmDelete: 'Voulez-vous vraiment supprimer cette saisie de temps ?',
      needProjects: 'Vous devez créer des projets actifs avant d’enregistrer du temps.',
      goToProjects: 'Aller aux projets',
      startSetupWizard: 'démarrer l’assistant de configuration',
      applyFiltersTitle: 'Appliquer les filtres sélectionnés à la liste des saisies de temps',
      clearFiltersTitle: 'Effacer tous les filtres et afficher toutes les saisies de temps',
      noEntries:
        'Aucune saisie de temps trouvée. Enregistrez votre première saisie de temps pour commencer.',
      clickToView: 'Cliquer pour afficher {key}-{number}',
      budgetExceeded: '- budget dépassé',
      submitted: 'Soumis',
      worklogsTab: 'Journaux de travail',
    },

    // Organisations (anciennement Clients)
    organizations: {
      title: 'Organisations',
      subtitle: 'Gérer vos organisations clientes',
      addOrganization: 'Ajouter une organisation',
      noOrganizations:
        'Aucune organisation trouvée. Créez votre première organisation pour commencer.',
      name: 'Nom de l’organisation',
      emailOptional: 'E-mail (optionnel)',
      contactPersonOptional: 'Personne de contact (facultative)',
      failedToSave: 'Échec de l’enregistrement de l’organisation',
      failedToDelete: 'Échec de la suppression de l’organisation',
      deleteOrganization: 'Supprimer l’organisation',
      confirmDelete: 'Voulez-vous vraiment supprimer « {name} » ?',
    },

    // Permissions
    permissions: {
      title: 'Autorisations du projet',
      managePermissions: 'Gérer les autorisations',
      managers: 'Responsables',
      members: 'Membres',
      addManager: 'Ajouter un responsable',
      addMember: 'Ajouter un membre',
      removeManager: 'Retirer le responsable',
      removeMember: 'Retirer le membre',
      noManagers: 'Aucun responsable assigné',
      noManagersHint:
        'Sans responsable assigné, seuls les administrateurs globaux et les utilisateurs autorisés à gérer tous les projets de temps et relevés peuvent gérer ce projet',
      noMembers: 'Aucun membre assigné',
      noMembersHint:
        'Lorsqu’aucun membre n’est assigné, n’importe qui peut imputer du temps sur ce projet',
      grantedAt: 'Ajouté',
      confirmRemove: 'Voulez-vous vraiment retirer {name} ?',
      failedToAdd: 'Échec de l’ajout',
      failedToRemove: 'Échec du retrait',
      managersNote: 'Responsables :',
      managersNoteText:
        'Peuvent modifier les paramètres du projet, gérer les membres et voir toutes les saisies de temps pour ce projet.',
      membersNote: 'Membres :',
      membersNoteText:
        'Peuvent imputer du temps sur ce projet et voir leurs propres saisies de temps.',
    },
  },

  timeProject: {
    editProject: 'Modifier le projet',
    newProject: 'Nouveau projet',
    projectName: 'Nom du projet',
    status: 'Statut',
    customerOptional: 'Client (optionnel)',
    none: 'Aucun',
    categoryOptional: 'Catégorie (facultative)',
    hourlyRate: 'Taux horaire',
    hourlyRateHelper: 'Les montants sont affichés en {currency}.',
    currency: 'Devise',
    currencyInherit: "Par défaut de l'instance ({currency})",
    maxHours: 'Heures max',
    maxHoursPlaceholder: 'Aucune limite',
    maxHoursHint: 'Budget optionnel pour les rapports',
    projectColor: 'Couleur du projet',
    updateProject: 'Mettre à jour le projet',
    createProject: 'Créer le projet',
  },

  timeProjectCategory: {
    editCategory: 'Modifier la catégorie',
    newCategory: 'Nouvelle catégorie',
    categoryName: 'Nom de la catégorie',
    categoryNamePlaceholder: 'Développement, Marketing, Opérations…',
    optionalDescription: 'Description optionnelle…',
    updateCategory: 'Mettre à jour la catégorie',
    createCategory: 'Créer la catégorie',
  },
};
